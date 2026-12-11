package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"kedgr/internal/nodeproto"
	"kedgr/internal/strictjson"
)

// errComposeUnavailable is a Host that cannot run Compose: the agent's own without a Compose, or a node without the CLI.
var errComposeUnavailable = errors.New("compose unavailable")

// UseCompose makes the agent's own Host run Compose commands with c. The agent calls it once, before any request, with
// the same Compose its deploy controller runs, so the two never differ.
func (h *Hosts) UseCompose(c Compose) {
	if d, ok := h.byName[h.agent].(*daemon); ok {
		d.compose = &c
	}
}

// RunCompose runs one Compose command for r.Project on this Host's server. The agent's own Host runs the Compose that
// UseCompose gave it in r's directories, and answers "compose unavailable" without one. A registered server's Host sends
// the command to its kedgr node over the node's authenticated connection, with the regular files of r.Dir, r.Files as
// the override files and r.DockerConfig's config.json, and the node runs it in its own directories (plan 4d). An exit
// status other than 0 is a *ComposeExitError, with Compose's output, on either Host.
func (d *daemon) RunCompose(ctx context.Context, r ComposeRun) ([]byte, []byte, error) {
	if d.token == nil {
		if d.compose == nil {
			return nil, nil, errComposeUnavailable
		}
		return d.compose.Run(ctx, r)
	}
	body, err := composeRequest(r)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+nodeproto.ComposePath, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	_, ownsProject := r.Command.(ComposeUp)
	if !ownsProject {
		_, ownsProject = r.Command.(ComposeInstall)
	}
	// The untimed client has neither a total timeout nor ResponseHeaderTimeout: the node writes headers only after
	// Compose exits, so an up or down runs as long as its context lets it while the dial timeout still bounds connect.
	resp, err := d.untimed().Do(req)
	if err != nil {
		if ownsProject {
			d.invalidateComposeRefusals(r.Project)
		}
		return nil, nil, d.transportError(ctx, err)
	}
	defer resp.Body.Close() //nolint:errcheck // The decoded answer determines the result.
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusServiceUnavailable:
		return nil, nil, errComposeUnavailable
	default:
		// What the node sent never reaches the error: the status is enough to classify it.
		return nil, nil, &remoteError{message: fmt.Sprintf("kedgr node refused the Compose request with status %d", resp.StatusCode), cause: ErrTransport}
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 3*MaxComposeOutput+1<<20))
	if err != nil {
		if ownsProject {
			d.invalidateComposeRefusals(r.Project)
		}
		return nil, nil, d.parseError(ctx, err)
	}
	// nodeproto.ComposeResult, with its exit status as a pointer: an answer without one is no run that succeeded.
	var result struct {
		Exit   *int   `json:"exit"`
		Stdout []byte `json:"stdout"`
		Stderr []byte `json:"stderr"`
	}
	if err := strictjson.Unmarshal(answer, &result); err != nil {
		if ownsProject {
			d.invalidateComposeRefusals(r.Project)
		}
		return nil, nil, d.parseError(ctx, err)
	}
	if result.Exit == nil {
		if ownsProject {
			d.invalidateComposeRefusals(r.Project)
		}
		return nil, nil, d.parseError(ctx, errComposeNoExit)
	}
	if *result.Exit != 0 {
		return result.Stdout, result.Stderr, &ComposeExitError{Code: *result.Exit}
	}
	if ownsProject {
		d.invalidateComposeRefusals(r.Project)
	}
	return result.Stdout, result.Stderr, nil
}

// errComposeNoExit is a node's Compose result without an exit status.
var errComposeNoExit = errors.New("compose result has no exit status")

// errComposeFiles is a project directory a node cannot take: too many files or bytes, or a name the node refuses.
var errComposeFiles = errors.New("compose files cannot be sent to the server")

// composeRequest is the body of r for a node: the regular files under r.Dir by relative, "/"-separated name, unless
// r.NoFiles; each of r.Files by its position and base name; and the registry auth.
func composeRequest(r ComposeRun) ([]byte, error) {
	wire, ok := WireCommand(r.Command)
	if !ok {
		return nil, errors.New("compose command has no wire form")
	}
	req := nodeproto.ComposeRequest{Project: r.Project, Command: wire, NoFiles: r.NoFiles}
	size := 0
	add := func(files *[]nodeproto.ComposeFile, name, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return errComposeFiles
		}
		size += len(data)
		if !nodeproto.ValidComposeFileName(name) || len(req.Files)+len(req.Extra) >= nodeproto.MaxComposeFiles || size > nodeproto.MaxComposeBytes {
			return errComposeFiles
		}
		*files = append(*files, nodeproto.ComposeFile{Name: name, Data: data})
		return nil
	}
	if !r.NoFiles {
		err := filepath.WalkDir(r.Dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return errComposeFiles
			}
			if !e.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(r.Dir, path)
			if err != nil {
				return errComposeFiles
			}
			return add(&req.Files, filepath.ToSlash(rel), path)
		})
		if err != nil {
			return nil, errComposeFiles
		}
	}
	for i, f := range r.Files {
		if err := add(&req.Extra, fmt.Sprintf("%d-%s", i, filepath.Base(f)), f); err != nil {
			return nil, err
		}
	}
	if r.DockerConfig != "" {
		data, err := os.ReadFile(filepath.Join(r.DockerConfig, "config.json"))
		if err != nil {
			return nil, errComposeFiles
		}
		size += len(data)
		if size > nodeproto.MaxComposeBytes {
			return nil, errComposeFiles
		}
		req.DockerConfig = data
	}
	return json.Marshal(req)
}
