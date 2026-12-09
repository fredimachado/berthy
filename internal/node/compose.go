package node

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"kedgr/internal/engine"
	"kedgr/internal/fsretry"
	"kedgr/internal/logctx"
	"kedgr/internal/nodeproto"
	"kedgr/internal/strictjson"
)

// maxComposeBody bounds a ComposeRequest's body: its files in base64, and room for the names and the rest.
const maxComposeBody = nodeproto.MaxComposeBytes/3*4 + 1<<20

// composeLocks holds one mutex per Compose project, so one request at a time works in a project's directories.
type composeLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (l *composeLocks) lock(project string) func() {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*sync.Mutex{}
	}
	m := l.locks[project]
	if m == nil {
		m = &sync.Mutex{}
		l.locks[project] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// composeRequest is a decoded, checked ComposeRequest.
type composeRequest struct {
	nodeproto.ComposeRequest
	command engine.ComposeCommand
}

// decodeCompose reads and checks a ComposeRequest. Every invalid body is false, and nothing is written for it.
func decodeCompose(body io.Reader) (composeRequest, bool) {
	b, err := io.ReadAll(io.LimitReader(body, maxComposeBody+1))
	if err != nil || len(b) > maxComposeBody {
		return composeRequest{}, false
	}
	var req composeRequest
	if strictjson.Unmarshal(b, &req.ComposeRequest) != nil || !engine.ValidComposeProject(req.Project) {
		return composeRequest{}, false
	}
	command, ok := engine.CommandOfWire(req.Command)
	if !ok {
		return composeRequest{}, false
	}
	req.command = command
	_, down := command.(engine.ComposeDown)
	if req.NoFiles != (len(req.Files) == 0) || req.NoFiles && (!down || len(req.Extra) > 0) {
		return composeRequest{}, false
	}
	size := len(req.DockerConfig)
	for _, files := range [][]nodeproto.ComposeFile{req.Files, req.Extra} {
		seen := map[string]bool{}
		for _, f := range files {
			if !nodeproto.ValidComposeFileName(f.Name) || seen[f.Name] {
				return composeRequest{}, false
			}
			seen[f.Name] = true
			size += len(f.Data)
		}
	}
	if len(req.Files)+len(req.Extra) > nodeproto.MaxComposeFiles || size > nodeproto.MaxComposeBytes {
		return composeRequest{}, false
	}
	return req, true
}

// compose runs one Compose command for a project in the node's Compose root (plan 4d). config and hash run in the
// project's stage directory and never make its directory. up writes the files into a fresh directory that replaces the
// project's, which makes the project Kedgr's on this node, and runs there. restart and ps run in the project's directory,
// and a down there when it exists; a down --volumes that exits 0 removes it. The override files and the registry auth
// are written for the run alone, mode 0600 in a 0700 directory, and removed after it. The request's context bounds the
// run. Nothing of the request's files reaches a log.
func (n *node) compose(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeCompose(r.Body)
	if !ok {
		refuse(w, r, http.StatusBadRequest, nodeproto.FaultBody)
		return
	}
	if len(n.composer.Command) == 0 {
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	}
	if _, err := exec.LookPath(n.composer.Command[0]); err != nil {
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	}
	defer n.composeLocks.lock(req.Project)()
	result, err := n.runCompose(r.Context(), req)
	switch {
	case errors.Is(err, errComposeRun):
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	case err != nil:
		logctx.From(r.Context(), nil).Warn("node cannot write a Compose project's files")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, result)
	logAnswer(r, http.StatusOK)
}

// errComposeRun is a Compose CLI the node could not run, or a run its request's context ended.
var errComposeRun = errors.New("node: compose could not run")

// runCompose prepares req's directories and runs it. An error is a file the node could not write, or errComposeRun.
func (n *node) runCompose(ctx context.Context, req composeRequest) (nodeproto.ComposeResult, error) {
	root := n.composeRoot
	if err := os.MkdirAll(root, 0700); err != nil {
		return nodeproto.ComposeResult{}, err
	}
	project, stage := filepath.Join(root, req.Project), filepath.Join(root, req.Project+".stage")
	dir := project
	_, deployed := os.Lstat(project)
	switch req.command.(type) {
	case engine.ComposeConfig, engine.ComposeHash:
		if err := writeDir(stage, req.Files); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		dir = stage
	case engine.ComposeUp:
		next := filepath.Join(root, req.Project+".next")
		if err := writeDir(next, req.Files); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		if err := fsretry.RemoveAll(project); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		if err := fsretry.Rename(next, project); err != nil {
			return nodeproto.ComposeResult{}, err
		}
	case engine.ComposeRestart, engine.ComposePS:
		if deployed != nil {
			return nodeproto.ComposeResult{Exit: 1, Stderr: []byte(nodeproto.ComposeNotDeployed)}, nil
		}
	case engine.ComposeDown:
		// A down runs in the deployed project's directory. Without it, the request's files, or none, are staged.
		if deployed != nil || req.NoFiles {
			if err := writeDir(stage, req.Files); err != nil {
				return nodeproto.ComposeResult{}, err
			}
			dir = stage
		}
	}
	run := engine.ComposeRun{Project: req.Project, Dir: dir, Command: req.command, NoFiles: req.NoFiles}
	if len(req.Extra) > 0 {
		extra := filepath.Join(root, req.Project+".extra")
		if err := writeDir(extra, req.Extra); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		defer fsretry.RemoveAll(extra) //nolint:errcheck // The next request for the project clears it first.
		for _, f := range req.Extra {
			run.Files = append(run.Files, filepath.Join(extra, filepath.FromSlash(f.Name)))
		}
	}
	if len(req.DockerConfig) > 0 {
		auth := filepath.Join(root, req.Project+".auth")
		if err := writeDir(auth, []nodeproto.ComposeFile{{Name: "config.json", Data: req.DockerConfig}}); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		defer fsretry.RemoveAll(auth) //nolint:errcheck // The next request for the project clears it first.
		run.DockerConfig = auth
	}
	stdout, stderr, err := n.composer.Run(ctx, run)
	var exit *engine.ComposeExitError
	switch {
	case errors.As(err, &exit):
		return nodeproto.ComposeResult{Exit: exit.Code, Stdout: stdout, Stderr: stderr}, nil
	case err != nil:
		return nodeproto.ComposeResult{}, errComposeRun
	}
	if down, ok := req.command.(engine.ComposeDown); ok && (down.Volumes || down.Forget) {
		// The project and its volumes are gone, or the app is removed, so it is no longer Kedgr's here, and its files and
		// .env do not outlive it.
		if err := fsretry.RemoveAll(project); err != nil {
			return nodeproto.ComposeResult{}, err
		}
	}
	return nodeproto.ComposeResult{Stdout: stdout, Stderr: stderr}, nil
}

// writeDir makes dir afresh, mode 0700, and writes files into it, each mode 0600 under directories of mode 0700.
func writeDir(dir string, files []nodeproto.ComposeFile) error {
	if err := fsretry.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(p, f.Data, 0600); err != nil {
			return err
		}
	}
	return nil
}
