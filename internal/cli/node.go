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

// nodeArgs checks the whole kedgr node line: help flags, and at most one --config PATH, which is required without help.
// -- ends the arguments wherever it stands, so it is never the path and never allowed; a repeated --config would drop one
// of the paths the operator typed. A help flag never excuses the rest of the line.
func nodeArgs(args []string) (config string, help, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case isHelpFlag(args[i]):
			help = true
		case args[i] == "--config" && config == "" && i+1 < len(args) && args[i+1] != "" && args[i+1] != "--":
			i++
			config = args[i]
		default:
			return "", false, false
		}
	}
	return config, help, help || config != ""
}

// runNode is kedgr node --config PATH: it serves this server's Docker to the control agent, filtered by the node
// protocol's allowlist, on the address node.json names. It checks its arguments before it reads any file.
func runNode(args []string, out, errout io.Writer) (code int) {
	config, help, ok := nodeArgs(args)
	if !ok {
		fmt.Fprintln(errout, nodeUsage)
		return 2
	}
	if help {
		code, _ := localFlags{localStringFlag("--config", &config)}.help(args, out, errout, "node")
		return code
	}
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
