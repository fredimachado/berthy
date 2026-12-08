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
//   - every request's context ends, which also ends a bridged stream: the proxy closes Docker's side of an upgraded
//     connection when its request's context ends;
//   - Shutdown gives the remaining requests ShutdownGrace, and Close then closes the connections of any still running,
//     such as one whose client paused its body;
//   - Serve waits for every handler, upgraded ones included, which Shutdown does not track.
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
	go func() { served <- server.Serve(ln) }()
	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}
	stop()
	shutdownCtx, done := context.WithTimeout(context.WithoutCancel(ctx), ShutdownGrace)
	defer done()
	unclean := server.Shutdown(shutdownCtx) != nil
	if unclean {
		_ = server.Close() //nolint:errcheck // Close's only error is the listener's, already closed by Shutdown
	}
	if serveErr == nil {
		serveErr = <-served
	}
	handlers.closeAndWait()
	switch {
	case !errors.Is(serveErr, http.ErrServerClosed):
		return serveErr
	case unclean:
		return ErrUncleanShutdown
	}
	return nil
}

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
