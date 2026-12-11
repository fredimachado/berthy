// Package swarmjointest supplies the pipe-backed Docker shared by join-helper tests.
package swarmjointest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

const WorkerToken = "SWMTKN-1-test-worker"
const ManagerToken = "SWMTKN-1-test-manager"

type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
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

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	a, b := net.Pipe()
	select {
	case l.conns <- b:
		return a, nil
	case <-l.done:
	case <-ctx.Done():
	}
	// No server accepted the pair on these paths.
	_ = a.Close() //nolint:errcheck // The canceled dial determines the result; this end was never accepted.
	_ = b.Close() //nolint:errcheck // The canceled dial determines the result; this end was never accepted.
	return nil, errors.New("pipe dial canceled")
}

type Call struct {
	Method, Path string
	Body         []byte
}

func Docker(t testing.TB, calls chan<- Call) func(context.Context) (net.Conn, error) {
	t.Helper()
	l := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		select {
		case calls <- Call{r.Method, r.URL.RequestURI(), body}:
		default:
			http.Error(w, "request recording unavailable", http.StatusInternalServerError)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/swarm" {
			_, _ = io.WriteString(w, `{"Version":{"Index":7},"Spec":{"Name":"kept"},"JoinTokens":{"Worker":"`+WorkerToken+`","Manager":"`+ManagerToken+`"}}`) //nolint:errcheck // The caller checks the reply; a disconnected client cannot read it.
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	if err := s.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	return l.dial
}
