package engine

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logs"
)

// withholdingNode is a node that answers an exec create and a container inspect at once, and holds every other request,
// such as an exec start, an attach or a log stream, without an answer until release is closed. held gets one value per
// request it holds.
func withholdingNode(release <-chan struct{}, held chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/c1/exec":
			io.WriteString(w, `{"Id":"e1"}`) //nolint:errcheck // The agent's decode determines the result.
			return
		case "/v1.44/containers/c1/json":
			io.WriteString(w, `{"Id":"c1","Config":{"Tty":false}}`) //nolint:errcheck // The agent's decode determines the result.
			return
		}
		held <- r.URL.Path
		<-release
	})
}

// A registered server's node that accepts a streamed or upgraded request and never answers it does not hold the agent: an
// exec session's start, an attach and a log stream each fail with a fixed text once remoteHeaderTimeout has passed, even
// on a context that is never cancelled.
func TestRemoteStreamsBoundTheWaitForAnAnswer(t *testing.T) {
	for name, open := range map[string]func(ctx context.Context, h *daemon) error{
		"exec start": func(ctx context.Context, h *daemon) error {
			_, _, err := h.StartExecSession(ctx, "c1", []string{"sh"}, false)
			return err
		},
		"attach session": func(ctx context.Context, h *daemon) error {
			_, err := h.AttachSession(ctx, "c1")
			return err
		},
		"attach": func(ctx context.Context, h *daemon) error {
			_, _, _, err := h.Attach(ctx, "c1", true)
			return err
		},
		"log stream": func(ctx context.Context, h *daemon) error {
			_, _, err := h.Open(ctx, "c1", logs.OpenOptions{Follow: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newPipeListener()
				release, held := make(chan struct{}), make(chan string, 1)
				serveOn(t, l, withholdingNode(release, held))
				t.Cleanup(func() { close(release) })
				h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
				t.Cleanup(h.http.CloseIdleConnections)
				ctx := context.WithoutCancel(t.Context())
				start := time.Now()
				err := open(ctx, h)
				elapsed := time.Since(start)
				if err == nil || err.Error() != errNoAnswer.Error() {
					t.Fatalf("err = %v, want %q", err, errNoAnswer)
				}
				if elapsed != remoteHeaderTimeout {
					t.Errorf("failed after %v, want %v", elapsed, remoteHeaderTimeout)
				}
				select {
				case <-held:
				default:
					t.Error("the node never held the request")
				}
			})
		})
	}
}

// peerClosedConn is a connection whose peer has closed it: like net.Pipe's, it refuses a new deadline once that happened.
type peerClosedConn struct{ net.Conn }

func (peerClosedConn) SetDeadline(time.Time) error { return io.ErrClosedPipe }

// A node that switches protocols and then closes the stream at once gives an empty stream, not a failed attach: clearing
// the handshake's deadline on a connection the peer has closed is not an error.
func TestRemoteStreamThatEndsAtOnceIsEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newPipeListener()
		serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n") //nolint:errcheck // The agent's read determines the result.
			conn.Close()                                                                                 //nolint:errcheck // The stream ends here.
		}))
		h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, func(ctx context.Context) (net.Conn, error) {
			c, err := l.connect(ctx)
			if err != nil {
				return nil, err
			}
			return peerClosedConn{c}, nil
		})
		t.Cleanup(h.http.CloseIdleConnections)
		out, _, _, err := h.Attach(context.WithoutCancel(t.Context()), "c1", false)
		if err != nil {
			t.Fatalf("attach to a stream that ends at once: %v", err)
		}
		defer out.Close() //nolint:errcheck // The read determines the result.
		if b, err := io.ReadAll(out); err != nil || len(b) != 0 {
			t.Errorf("read %q, %v; want an empty stream", b, err)
		}
	})
}

// The bound covers only the wait for the node's answer: an attach the node answers at once stays open past it, and a log
// stream whose headers came at once keeps streaming.
func TestRemoteStreamsOutliveTheBoundOnceAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newPipeListener()
		serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1.44/containers/c1/json" {
				io.WriteString(w, `{"Id":"c1","Config":{"Tty":true}}`) //nolint:errcheck // The agent's decode determines the result.
				return
			}
			if r.URL.Path == "/v1.44/containers/c1/logs" {
				w.(http.Flusher).Flush()
				<-time.After(2 * remoteHeaderTimeout)
				io.WriteString(w, "late line\n") //nolint:errcheck // The agent's read determines the result.
				return
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n") //nolint:errcheck // The agent's read determines the result.
			rw.Flush()                                                                             //nolint:errcheck // The agent's read determines the result.
			<-time.After(2 * remoteHeaderTimeout)
			conn.Write([]byte("late output")) //nolint:errcheck // The agent's read determines the result.
		}))
		h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
		t.Cleanup(h.http.CloseIdleConnections)
		ctx := context.WithoutCancel(t.Context())
		s, err := h.AttachSession(ctx, "c1")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close() //nolint:errcheck // The read determines the result.
		got := make([]byte, len("late output"))
		if _, err := io.ReadFull(s, got); err != nil || string(got) != "late output" {
			t.Errorf("attach read %q, %v; want the output sent after the bound", got, err)
		}
		r, _, err := h.Open(ctx, "c1", logs.OpenOptions{Follow: true})
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close() //nolint:errcheck // The read determines the result.
		if b, err := io.ReadAll(r); err != nil || string(b) != "late line\n" {
			t.Errorf("log stream read %q, %v; want the line sent after the bound", b, err)
		}
	})
}
