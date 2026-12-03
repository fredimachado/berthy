package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"berthy/internal/agentclient"
	"berthy/internal/manifest"
	"berthy/internal/scope"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is what the server reports to its client.
const Version = "dev"

// ValueFlags lists the options understood by Run. Each consumes the following argument.
func ValueFlags() []string { return []string{"-e", "--config", "--manifest-dir", "--project"} }

// nopCloser lets the transport finish without closing the standard output of the process.
type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// readOnly is how every stderr reason starts: berthy mcp offers read tools only.
const readOnly = "berthy mcp offers read tools only: "

// writeAccess decides from the agent's description of the token whether the server offers execute_resource_command. reason is
// the one stderr line when it does not, and "" when it does; it never holds the token.
func writeAccess(id agentclient.Identity, err error, t *agentclient.Target) (writes bool, reason string) {
	if err != nil {
		var statusErr *agentclient.HTTPStatusError
		switch {
		case errors.As(err, &statusErr):
			if statusErr.Status == http.StatusNotFound {
				return false, readOnly + "the agent cannot describe the token; it may run an older release (upgrade it with berthy setup)"
			}
			return false, readOnly + fmt.Sprintf("cannot verify the token: agent returned HTTP %d", statusErr.Status)
		case errors.Is(err, agentclient.ErrInvalidResponse):
			return false, readOnly + "cannot verify the token: invalid agent response"
		default:
			return false, readOnly + "cannot verify the token: " + agentclient.ConnectionMessage(t.Base, err, t.Redact)
		}
	}
	if !id.Agent {
		return false, readOnly + "the token is not an agent token, so the agent would not hold its changes for approval; give berthy mcp a token made with berthy token create --agent"
	}
	if id.Scope == "deploy" || id.Scope == "admin" {
		return true, ""
	}
	return false, readOnly + "the agent token has the read scope; execute_resource_command needs deploy or admin"
}

// Run is "berthy mcp -e ENV [--project NAME] [--config CONFIG] [--manifest-dir DIR]": it serves MCP over stdin and stdout until
// stdin ends or the process is stopped. Nothing but protocol messages goes to stdout; every other line goes to stderr, and none
// holds the token.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var env, config, project string
	var projectGiven bool
	dir := manifest.DefaultDir()
	flags := ValueFlags()
	for i := 0; i < len(args); i++ {
		if slices.Contains(flags, args[i]) {
			if i+1 == len(args) {
				fmt.Fprintf(stderr, "missing value for %s\n", args[i])
				return 2
			}
			i++
			switch args[i-1] {
			case "-e":
				env = args[i]
			case "--config":
				config = args[i]
			case "--project":
				project = args[i]
				projectGiven = true
			default:
				dir = args[i]
			}
		} else {
			fmt.Fprintf(stderr, "unknown argument %s\nusage: mcp -e ENV [--project NAME] [--config CONFIG] [--manifest-dir DIR]\n", args[i])
			return 2
		}
	}
	if !scope.ValidEnvironment(env) {
		fmt.Fprintln(stderr, "valid -e environment required")
		return 2
	}
	if projectGiven && !scope.ValidProject(project) {
		fmt.Fprintln(stderr, "valid --project required")
		return 2
	}
	path, err := agentclient.ConfigPath(config)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	target, err := agentclient.ResolveEnvOnly(path, agentclient.Selector{Project: project, Environment: env, ManifestDir: dir})
	if err != nil {
		fmt.Fprintln(stderr, err)
		if strings.HasPrefix(err.Error(), "no token for ") {
			fmt.Fprintln(stderr, "berthy mcp reads the token variable only: give it an agent token made with berthy token create --agent")
		}
		return 1
	}
	client := agentclient.NewHTTPClient()
	id, err := agentclient.TokenIdentity(ctx, client, target)
	writes, reason := writeAccess(id, err, target)
	if !writes {
		fmt.Fprintln(stderr, reason)
	}
	server := NewServer(Config{Target: target, ConfigPath: config, ManifestDir: dir, Version: Version, HTTP: client, Writes: writes})
	err = server.Run(ctx, &sdk.IOTransport{Reader: io.NopCloser(stdin), Writer: nopCloser{stdout}})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		fmt.Fprintln(stderr, "mcp server stopped:", target.Redact(err.Error()))
		return 1
	}
	return 0
}
