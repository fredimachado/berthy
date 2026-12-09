package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logs"
)

// rawAnswers answers each path of a remote's requests: an answer that starts with "HTTP/" is raw bytes written on the
// hijacked connection, which stays open until the client closes it, or is closed at once for a path in cut, and any other
// answer a JSON body. A path it does not hold gets a 404.
func rawAnswers(t *testing.T, answers map[string]string, cut ...string) *daemon {
	t.Helper()
	l := newPipeListener()
	serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(answer, "HTTP/") {
			io.WriteString(w, answer) //nolint:errcheck // The client's decode determines the result.
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()           //nolint:errcheck // The client's read determines the result.
		io.WriteString(conn, answer) //nolint:errcheck // The client's read determines the result.
		if !slices.Contains(cut, r.URL.Path) {
			io.Copy(io.Discard, conn) //nolint:errcheck // The client closing its end ends the answer.
		}
	}))
	h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
	t.Cleanup(h.http.CloseIdleConnections)
	return h
}

// jsonAnswer is a complete 200 answer with this JSON body.
func jsonAnswer(body string) string {
	return "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

// A remote response body that fails to read fails with fixed text, wherever it is read: a malformed chunked trailer,
// which net/http quotes in its error, reaches neither the log reader nor the event stream. A cut body still reads as
// io.ErrUnexpectedEOF, a canceled read as context.Canceled, and the end of a body as io.EOF.
func TestRemoteBodyReadErrorsHaveFixedText(t *testing.T) {
	trailer := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n" + syntheticSecret + "\r\n\r\n"
	synctest.Test(t, func(t *testing.T) {
		h := rawAnswers(t, map[string]string{
			"/v1.44/containers/c1/json": `{"Config":{"Tty":false}}`,
			"/v1.44/containers/c1/logs": trailer,
			"/v1.44/events":             trailer,
		})
		rc, _, err := h.Open(t.Context(), "c1", logs.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(rc)
		rc.Close() //nolint:errcheck // The read above determines the result.
		if err == nil || err.Error() != "invalid Docker response" {
			t.Errorf("log read: %v, want invalid Docker response", err)
		}
		st, err := h.Events(t.Context(), time.Time{}, EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.Next()
		st.Close() //nolint:errcheck // The read above determines the result.
		if err == nil || err.Error() != "invalid Docker response" {
			t.Errorf("event read: %v, want invalid Docker response", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := rawAnswers(t, map[string]string{
			"/v1.44/containers/c1/json": `{"Config":{"Tty":false}}`,
			"/v1.44/containers/c1/logs": "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nabc",
			"/v1.44/containers/c2/json": `{"Config":{"Tty":false}}`,
			"/v1.44/containers/c2/logs": "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n",
			"/v1.44/containers/c3/json": `{"Config":{"Tty":false}}`,
			"/v1.44/containers/c3/logs": "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabc",
		}, "/v1.44/containers/c1/logs")
		read := func(ctx context.Context, id string, after func()) error {
			rc, _, err := h.Open(ctx, id, logs.OpenOptions{})
			if err != nil {
				return err
			}
			defer rc.Close() //nolint:errcheck // The read determines the result.
			buf := make([]byte, 3)
			if _, err := io.ReadFull(rc, buf); err != nil {
				return err
			}
			after()
			_, err = rc.Read(buf)
			return err
		}
		if err := read(t.Context(), "c3", func() {}); err != io.EOF {
			t.Errorf("the end of a body: %v, want io.EOF", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if err := read(ctx, "c2", cancel); !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled read: %v, want context.Canceled", err)
		}
		if err := read(t.Context(), "c1", func() {}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a cut body: %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

// resetConn is a client's end of a connection to a node that is reset once the client has read headers ending with
// resetMarker: its next read fails as a TCP reset does.
type resetConn struct {
	net.Conn
	tail  []byte
	reset bool
}

const resetMarker = "X-Test-Reset: next\r\n\r\n"

func (c *resetConn) Read(p []byte) (int, error) {
	if c.reset {
		c.Close() //nolint:errcheck // The reset below is what the client reads.
		return 0, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	n, err := c.Conn.Read(p)
	c.tail = append(c.tail, p[:n]...)
	c.reset = bytes.Contains(c.tail, []byte(resetMarker))
	return n, err
}

// A connection reset after a node's answer began is no failure to reach the node: a log body read that it cuts keeps its
// fixed text, invalid Docker response, and is not ErrTransport, which means no answer arrived. A volume inspect whose
// body is cut short keeps its text and its cause, io.ErrUnexpectedEOF, which backup and restore report.
func TestAFailureAfterTheHeadersKeepsItsText(t *testing.T) {
	t.Run("a log read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newPipeListener()
			serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1.44/containers/c1/json":
					io.WriteString(w, `{"Config":{"Tty":false}}`) //nolint:errcheck // The client's decode determines the result.
					return
				case "/v1.44/containers/c1/logs":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						return
					}
					defer conn.Close()                                                                   //nolint:errcheck // The client's read determines the result.
					io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n"+resetMarker+"abc") //nolint:errcheck // The client's read determines the result.
					io.Copy(io.Discard, conn)                                                            //nolint:errcheck // The client closing its end ends the answer.
				}
			}))
			h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, func(ctx context.Context) (net.Conn, error) {
				conn, err := l.connect(ctx)
				if err != nil {
					return nil, err
				}
				return &resetConn{Conn: conn}, nil
			})
			t.Cleanup(h.http.CloseIdleConnections)
			rc, _, err := h.Open(t.Context(), "c1", logs.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.ReadAll(rc)
			rc.Close() //nolint:errcheck // The read above determines the result.
			if err == nil || err.Error() != "invalid Docker response" || !errors.Is(err, errInvalidResponse) || errors.Is(err, ErrTransport) {
				t.Errorf("a log read reset after the headers: %v, want invalid Docker response and not ErrTransport", err)
			}
		})
	})
	t.Run("a volume inspect", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := rawAnswers(t, map[string]string{"/v1.44/volumes/data": "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{\"Name\":"}, "/v1.44/volumes/data")
			_, err := h.VolumeExists(t.Context(), "data")
			if err == nil || err.Error() != "unexpected EOF" || !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrTransport) {
				t.Errorf("a volume inspect cut short: %v, want unexpected EOF", err)
			}
		})
	})
}

// An event a node sends that does not decode fails with fixed text: an out-of-range timeNano, which encoding/json quotes
// as the number it read, never reaches the caller. A feed cut inside an event still reads as io.ErrUnexpectedEOF, a
// canceled read as context.Canceled, and the end of the feed as io.EOF.
func TestRemoteEventDecodeErrorsHaveFixedText(t *testing.T) {
	const literal = "98765432109876543210"
	next := func(t *testing.T, ctx context.Context, body string, after func()) (Event, error) {
		t.Helper()
		h := rawAnswers(t, map[string]string{"/v1.44/events": body})
		st, err := h.Events(ctx, time.Time{}, EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close() //nolint:errcheck // Next determines the result.
		after()
		return st.Next()
	}
	synctest.Test(t, func(t *testing.T) {
		_, err := next(t, t.Context(), `{"Type":"container","timeNano":`+literal+`}`, func() {})
		if err == nil || err.Error() != "invalid Docker response" || !errors.Is(err, errInvalidResponse) {
			t.Errorf("an out-of-range timeNano: %v, want invalid Docker response", err)
		}
		if err != nil && strings.Contains(fmt.Sprintf("%+v %#v", err, err), literal) {
			t.Errorf("the error quotes what the node sent: %#v", err)
		}
		_, err = next(t, t.Context(), jsonAnswer(`{"Type":"container","Action":"start"`), func() {})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a cut event: %v, want io.ErrUnexpectedEOF", err)
		}
		_, err = next(t, t.Context(), jsonAnswer(``), func() {})
		if err != io.EOF {
			t.Errorf("the end of the feed: %v, want io.EOF", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		_, err = next(t, ctx, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", cancel)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled read: %v, want context.Canceled", err)
		}
	})
}

// Bytes a node sends after its answer, on a connection with no request waiting, are not logged anywhere: net/http logs
// such bytes through the standard logger when it keeps the connection for another request, so a remote client keeps
// none.
func TestUnsolicitedBytesFromANodeAreNotLogged(t *testing.T) {
	var standard bytes.Buffer
	log.SetOutput(&standard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	synctest.Test(t, func(t *testing.T) {
		h := rawAnswers(t, map[string]string{"/v1.44/info": jsonAnswer(`{}`) + "HTTP/1.1 200 OK " + syntheticSecret})
		var structured bytes.Buffer
		if _, err := h.Info(dockerDebugContext(t.Context(), &structured, slog.LevelDebug)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for name, out := range map[string]string{"the standard log": standard.String(), "the structured log": structured.String()} {
			if strings.Contains(out, syntheticSecret) {
				t.Errorf("%s holds what the node sent: %s", name, out)
			}
		}
	})
}
