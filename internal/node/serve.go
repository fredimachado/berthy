package node

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"kedgr/internal/logctx"
)

// ShutdownGrace is how long Serve lets requests finish once its context ends.
const ShutdownGrace = 5 * time.Second

// ErrUncleanShutdown is a shutdown that closed the connections of requests still running after ShutdownGrace.
var ErrUncleanShutdown = errors.New("node: requests outlived the shutdown")

// Serve serves h on ln, every request carrying logger, until ctx ends or serving fails. Then it stops in this order:
//   - every request's context ends, which also ends a bridged stream whose client still reads and writes: the proxy
//     closes Docker's side of an upgraded connection when its request's context ends;
//   - Shutdown stops accepting and closes connections as they go idle, and Serve waits for every handler, upgraded ones
//     included, both within ShutdownGrace;
//   - past ShutdownGrace, Serve closes every connection it accepted, hijacked or not, which ends any handler blocked on
//     one, such as a request whose client paused its body or an attach whose client stopped reading, and joins them.
//
// It answers serving's own error, ErrUncleanShutdown when it had to close connections, or nil.
func Serve(ctx context.Context, ln net.Listener, h http.Handler, logger *slog.Logger) error {
	base, stop := context.WithCancel(logctx.With(ctx, logger))
	defer stop()
	var handlers handlerGroup
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !handlers.enter() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			defer handlers.leave()
			h.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
		// No read or write timeout: log follows and Compose runs are long.
	}
	served := make(chan error, 1)
	conns := &connTracker{Listener: ln, open: map[*trackedConn]struct{}{}}
	go func() { served <- server.Serve(conns) }()
	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}
	stop()
	shutdownCtx, done := context.WithTimeout(context.WithoutCancel(ctx), ShutdownGrace)
	defer done()
	unclean := server.Shutdown(shutdownCtx) != nil
	if serveErr == nil {
		serveErr = <-served
	}
	// Shutdown no longer tracks a hijacked connection, so the handlers are joined against the same deadline.
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		handlers.closeAndWait()
	}()
	select {
	case <-joined:
	case <-shutdownCtx.Done():
		unclean = true
	}
	if unclean {
		conns.closeAll()
		<-joined
	}
	switch {
	case !errors.Is(serveErr, http.ErrServerClosed):
		return serveErr
	case unclean:
		return ErrUncleanShutdown
	}
	return nil
}

// connTracker is a listener that keeps every connection it accepted until that connection closes. http.Server stops
// tracking a connection a handler hijacked; this does not, so Serve can close it.
type connTracker struct {
	net.Listener
	mu     sync.Mutex
	open   map[*trackedConn]struct{}
	closed bool
}

func (l *connTracker) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: c, l: l}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = c.Close() //nolint:errcheck // Serve is already closing every connection
		return nil, net.ErrClosed
	}
	l.open[tc] = struct{}{}
	if _, ok := c.(closeWriter); ok {
		// The proxy half-closes each side of a bridged stream when the other side ends.
		return halfClosingConn{tc}, nil
	}
	return tc, nil
}

// closeAll closes every connection still open and any accepted later.
func (l *connTracker) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for c := range l.open {
		_ = c.Conn.Close() //nolint:errcheck // a connection that fails to close has ended either way
	}
}

// trackedConn is a connection connTracker accepted; closing it forgets it.
type trackedConn struct {
	net.Conn
	l *connTracker
}

func (c *trackedConn) Close() error {
	c.l.mu.Lock()
	delete(c.l.open, c)
	c.l.mu.Unlock()
	return c.Conn.Close()
}

type closeWriter interface{ CloseWrite() error }

// halfClosingConn is a trackedConn whose connection can close its write side.
type halfClosingConn struct{ *trackedConn }

func (c halfClosingConn) CloseWrite() error { return c.Conn.(closeWriter).CloseWrite() }

// handlerGroup counts the handlers running, so Serve can wait for them all. Once closed, it admits no new one: a request
// read just before its connection closed must not start after Serve stopped waiting.
type handlerGroup struct {
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

func (g *handlerGroup) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.running.Add(1)
	return true
}

func (g *handlerGroup) leave() { g.running.Done() }

func (g *handlerGroup) closeAndWait() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	g.running.Wait()
}
