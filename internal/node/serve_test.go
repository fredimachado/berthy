package node

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// pipeListener is a net.Listener whose connections are net.Pipe ends, so a server on it runs inside a synctest bubble.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

// dial answers the client end of a new connection, once the server has accepted it.
func (l *pipeListener) dial(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client
	case <-l.done:
		t.Fatal("the listener closed before the dial")
		return nil
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "pipe"} }

// TestServeClosesAPausedRequestAtShutdown pauses a create body midway, so the node's handler waits on the read. Once the
// context ends, Serve gives the request ShutdownGrace of virtual time, closes its connection, waits for the handler to
// return, and reports the shutdown as unclean.
func TestServeClosesAPausedRequestAtShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		noDocker := func(context.Context) (net.Conn, error) { return nil, errors.New("the test has no Docker") }
		h := newTestHandler(t, noDocker, fakeHost{})
		returned := make(chan struct{})
		ln := newPipeListener()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		served := make(chan error, 1)
		go func() {
			served <- Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				h.ServeHTTP(w, r)
			}), slog.New(slog.DiscardHandler))
		}()

		client := ln.dial(t)
		defer client.Close() //nolint:errcheck // teardown: the shutdown's result is already asserted
		go func() {
			// The node reads every byte sent; the declared length promises more, which never comes.
			_, _ = fmt.Fprintf(client, "POST /v1.44/volumes/create HTTP/1.1\r\nHost: node\r\nAuthorization: %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"Labels\"", bearer(testToken))
			_, _ = io.Copy(io.Discard, client) // drains whatever the node writes until it closes the connection
		}()
		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("the handler returned before the body ended")
		default:
		}

		start := time.Now()
		cancel()
		err := <-served
		if !errors.Is(err, ErrUncleanShutdown) {
			t.Fatalf("Serve: %v, want ErrUncleanShutdown", err)
		}
		if elapsed := time.Since(start); elapsed != ShutdownGrace {
			t.Fatalf("Serve returned after %v, want %v", elapsed, ShutdownGrace)
		}
		select {
		case <-returned:
		default:
			t.Fatal("Serve returned before the handler")
		}
	})
}

// TestServeEndsAnAttachAtShutdown holds an attach open through Serve. Once the context ends, Docker's side of the bridged
// connection closes, and Serve returns cleanly only after the attach's handler has returned.
func TestServeEndsAnAttachAtShutdown(t *testing.T) {
	d := scopedDocker(t)
	closed := make(chan struct{}, 1) // Docker's read ended: the node closed the connection
	var (
		mu         sync.Mutex
		dockerConn net.Conn
		attaches   sync.WaitGroup
	)
	d.setAttach(func(w http.ResponseWriter, _ *http.Request) {
		attaches.Add(1)
		defer attaches.Done()
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		mu.Lock()
		dockerConn = conn
		mu.Unlock()
		defer conn.Close() //nolint:errcheck // the test reads the close event, not the close's result
		_, _ = brw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nfrom docker")
		if brw.Flush() != nil {
			return
		}
		_, _ = io.Copy(io.Discard, brw) // ends when the node closes the connection
		select {
		case closed <- struct{}{}:
		default:
		}
	})
	h := newTestHandler(t, d.dial, fakeHost{})
	returned := make(chan struct{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var serveErr error               // written before serveDone closes
	serveDone := make(chan struct{}) // closed once Serve has returned, so cleanup can still see it after the body did
	go func() {
		defer close(serveDone)
		serveErr = Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") != "" {
				defer close(returned)
			}
			h.ServeHTTP(w, r)
		}), slog.New(slog.DiscardHandler))
	}()
	var client net.Conn
	t.Cleanup(func() {
		// Release whatever a failure left open, then join Serve and Docker's handler.
		cancel()
		if client != nil {
			client.Close() //nolint:errcheck // teardown: the shutdown's result is already asserted
		}
		mu.Lock()
		if dockerConn != nil {
			dockerConn.Close() //nolint:errcheck // as above
		}
		mu.Unlock()
		select {
		case <-serveDone:
		case <-time.After(watchdog):
			t.Error("Serve did not return after teardown released its connections")
		}
		attaches.Wait()
	})
	client, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetDeadline(time.Now().Add(watchdog)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(client, "POST /v1.44/containers/web.1.abc/attach?stream=1&stdout=1 HTTP/1.1\r\nHost: node\r\nAuthorization: %s\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n", bearer(testToken)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(client)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("attach: %v %v", resp, err)
	}
	readExactly(t, br, "from docker")

	cancel()
	select {
	case <-closed:
	case <-time.After(watchdog):
		t.Fatal("Docker's side of the attach stayed open after shutdown")
	}
	select {
	case <-serveDone:
		if serveErr != nil {
			t.Fatalf("Serve: %v", serveErr)
		}
	case <-time.After(watchdog):
		t.Fatal("Serve did not return after shutdown")
	}
	select {
	case <-returned:
	default:
		t.Fatal("Serve returned before the attach's handler")
	}
}
