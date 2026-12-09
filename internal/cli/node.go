package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strings"

	"kedgr/internal/engine"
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
		// The synopsis is the usage line's: --config is required, not one of optional [flags].
		printCommandHelp(out, "node", strings.TrimPrefix(nodeUsage, "usage: kedgr "), []string{"--config"}, func(string) bool { return true })
		return 0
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
	return serveNode(f, allow, nodeproto.ComposeRoot, slog.New(slog.NewTextHandler(errout, nil)))
}

// serveNode serves f's node with composeRoot as its Compose root. It binds the listener first: a second node started
// with the same address stops there, before it recovers a Compose root the serving node is working in (4d review r3
// F16). The handler recovers the root next; a root it cannot recover closes the listener and stops the node, which
// never serves with ownership recovery did not settle. It serves only after both.
func serveNode(f node.File, allow nodeproto.Allowlist, composeRoot string, logger *slog.Logger) (code int) {
	socket := f.DockerSocket
	docker := func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}
	ln, err := net.Listen("tcp", f.Listen)
	if err != nil {
		logger.Error(listenFailure(f.Listen, err))
		return 1
	}
	defer ln.Close() //nolint:errcheck // Serve's result, or the recovery's, determines the exit code.
	handler, err := node.Handler(f, allow, docker, metrics.NewHostReader(), engine.Compose{Command: f.ComposeCommand}, composeRoot)
	if err != nil {
		logger.Error("node cannot recover its Compose root")
		return 1
	}
	ctx, cancel := commandContext()
	defer finishInterrupt(ctx, cancel, &code)
	logger.Info(fmt.Sprintf("kedgr node %s listening on %s", version.String(), f.Listen))
	switch err := node.Serve(ctx, ln, handler, logger); {
	case errors.Is(err, node.ErrUncleanShutdown):
		logger.Error("node stopped with requests still running")
		return 1
	case err != nil:
		logger.Error(err.Error())
		return 1
	}
	return 0
}
