package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"time"

	"kedgr/internal/engine"
	"kedgr/internal/logctx"
	"kedgr/internal/metrics"
	"kedgr/internal/node"
	"kedgr/internal/nodeproto"
	"kedgr/internal/version"
)

const nodeUsage = "usage: kedgr node --config PATH"

// runNode is kedgr node --config PATH: it serves this server's Docker to the control agent, filtered by the node
// protocol's allowlist, on the address node.json names. It checks its arguments before it reads any file.
func runNode(args []string, out, errout io.Writer) (code int) {
	var config string
	flags := localFlags{localStringFlag("--config", &config)}
	if code, ok := flags.help(args, out, errout, "node"); ok {
		return code
	}
	// Exactly --config PATH: -- ends the arguments wherever it stands, so it is never the path, and a repeated flag would
	// drop one of the paths the operator typed.
	if len(args) != 2 || args[0] != "--config" || args[1] == "" || args[1] == "--" {
		fmt.Fprintln(errout, nodeUsage)
		return 2
	}
	config = args[1]
	if runtime.GOOS != "linux" {
		fmt.Fprintln(errout, "node requires Linux")
		return 1
	}
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		// TestShippedAllowlistIsValid keeps this unreachable in a release.
		fmt.Fprintln(errout, "node: invalid route table")
		return 1
	}
	f, err := node.LoadFile(config)
	if err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	logger := slog.New(slog.NewTextHandler(errout, nil))
	ln, err := net.Listen("tcp", f.Listen)
	if err != nil {
		logger.Error(listenFailure(f.Listen, err))
		return 1
	}
	defer ln.Close() //nolint:errcheck // Serve's result determines the exit code.
	ctx, cancel := commandContext()
	defer finishInterrupt(ctx, cancel, &code)
	socket := f.DockerSocket
	docker := func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}
	server := http.Server{
		Handler: node.Handler(f, allow, docker, metrics.NewHostReader(), engine.Compose{Command: f.ComposeCommand}, nodeproto.ComposeRoot),
		// Every request carries the node's logger. Its context ends at shutdown, which also ends a bridged stream.
		BaseContext:       func(net.Listener) context.Context { return logctx.With(ctx, logger) },
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
		// No read or write timeout: log follows and Compose runs are long.
	}
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		<-ctx.Done()
		shutdownCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_ = server.Shutdown(shutdownCtx) //nolint:errcheck // Serve determines the node's exit; the deadline bounds handler cleanup.
	}()
	logger.Info(fmt.Sprintf("kedgr node %s listening on %s", version.String(), f.Listen))
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error(err.Error())
		cancel()
		<-shutdown
		return 1
	}
	<-shutdown
	return 0
}
