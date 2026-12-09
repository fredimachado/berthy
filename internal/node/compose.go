package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
	// The decoded command cannot tell an absent field from its zero value; the body can.
	var present struct {
		Command map[string]json.RawMessage `json:"command"`
	}
	if json.Unmarshal(b, &present) != nil || !commandFieldsAllowed(present.Command) {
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

// commandFields are the fields a command of each kind may carry. Any other field is refused when it is present, even with
// its zero value, such as "volumes":false on a ps (4d).
var commandFields = map[string][]string{
	nodeproto.ComposeKindConfig:  {"kind"},
	nodeproto.ComposeKindHash:    {"kind", "services"},
	nodeproto.ComposeKindUp:      {"kind", "mode", "services"},
	nodeproto.ComposeKindRestart: {"kind"},
	nodeproto.ComposeKindPS:      {"kind"},
	nodeproto.ComposeKindDown:    {"kind", "volumes", "forget"},
	nodeproto.ComposeKindInstall: {"kind"},
}

// commandFieldsAllowed reports whether every field present in command, a ComposeCommand's JSON object, is one its kind
// takes. An unknown kind is left to CommandOfWire.
func commandFieldsAllowed(command map[string]json.RawMessage) bool {
	var kind string
	if json.Unmarshal(command["kind"], &kind) != nil {
		return false
	}
	allowed, ok := commandFields[kind]
	if !ok {
		return true
	}
	for field := range command {
		if !slices.Contains(allowed, field) {
			return false
		}
	}
	return true
}

// compose runs one Compose command for a project in the node's Compose root, laid out as the comment on runCompose says
// (plan 4d). config and hash never make the project's directory; up makes it, which makes the project Kedgr's on this
// node. The request's context bounds the run. Nothing of the request's files reaches a log.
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
	// The whole configured command must run, not only its first word: docker without its Compose plugin is found on the
	// path, and its failures would otherwise come back as Compose results after the node wrote the project's files.
	// version runs with HOME at the Compose root, so only system-wide plugins count, as for every run.
	if _, err := exec.LookPath(n.composer.Command[0]); err != nil {
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	}
	if _, err := n.composer.Version(r.Context(), n.composeRoot); err != nil {
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	}
	if n.composeSwept != nil {
		logctx.From(r.Context(), nil).Warn("node could not clear its Compose root at start")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer n.composeLocks.lock(req.Project)()
	result, err := n.runCompose(r.Context(), req)
	switch {
	case errors.Is(err, errComposeRun):
		refuse(w, r, http.StatusServiceUnavailable, nodeproto.FaultCompose)
		return
	case errors.Is(err, errComposeEntry):
		logctx.From(r.Context(), nil).Warn("node refuses a Compose project entry that is not a directory")
		w.WriteHeader(http.StatusInternalServerError)
		return
	case err != nil:
		logctx.From(r.Context(), nil).Warn("node cannot write a Compose project's files")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, result)
	logAnswer(r, http.StatusOK)
}

var (
	// errComposeRun is a Compose CLI the node could not run, or a run its request's context ended.
	errComposeRun = errors.New("node: compose could not run")
	// errComposeEntry is a project's entry under the Compose root that is not a directory, such as a symlink.
	errComposeEntry = errors.New("node: compose project entry is not a directory")
)

// projectDirs are the Compose root's entries for one project.
type projectDirs struct{ project, stage, run, next, prev string }

func dirsOf(root, project string) projectDirs {
	p := filepath.Join(root, project)
	return projectDirs{project: p, stage: p + ".stage", run: p + ".run", next: p + ".next", prev: p + ".prev"}
}

// The Compose root's entries, for a project P (plan 4d):
//
//   - P is the deployed project: the files of its last up that Compose ran to exit 0, .env included. A real directory
//     there makes P's objects Kedgr's on this node (scope.go). A symlink or any other entry at P is refused before
//     anything runs, and an Lstat error other than not-exist is a fault, never taken for absence.
//   - P.stage holds one request's files when it runs outside P: a config, a hash, or a down without P. It is removed when
//     that request ends, on success and on failure, and every request for P removes a stale one.
//   - P.run holds one run's override files (extra/) and registry auth (auth/). It is removed when the run ends; its
//     removal is set up before the first write, so a write that fails partway leaves nothing.
//   - P.next holds an up's files until they become P, and P.prev holds the P they replace until Compose up exits 0. A
//     failed up puts P.prev back; a failed first up, which has none, leaves no P and so no ownership. An install, an
//     adoption's, replaces P the same way and runs nothing, so it succeeds once its files are P.
//
// A node stopped during a request leaves some of these behind. Handler sweeps the root before the node serves: P.prev
// goes back to P, because the up it belonged to never reported success, and P.stage, P.run and P.next are removed. A
// down --volumes or a forget down that exits 0 removes P. Every directory is mode 0700 and every file mode 0600.
//
// runCompose prepares req's directories and runs it. An error is a file the node could not write or remove,
// errComposeEntry, or errComposeRun.
func (n *node) runCompose(ctx context.Context, req composeRequest) (result nodeproto.ComposeResult, err error) {
	if err := os.MkdirAll(n.composeRoot, 0700); err != nil {
		return nodeproto.ComposeResult{}, err
	}
	d := dirsOf(n.composeRoot, req.Project)
	deployed, err := isDeployed(d.project)
	if err != nil {
		return nodeproto.ComposeResult{}, err
	}
	defer removeTransient(d.stage, &err)
	defer removeTransient(d.run, &err)
	dir := d.project
	switch req.command.(type) {
	case engine.ComposeConfig, engine.ComposeHash:
		if err := writeDir(d.stage, req.Files); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		dir = d.stage
	case engine.ComposeUp, engine.ComposeInstall:
		return n.up(ctx, req, d, deployed)
	case engine.ComposeRestart, engine.ComposePS:
		if !deployed {
			return nodeproto.ComposeResult{Exit: 1, Stderr: []byte(nodeproto.ComposeNotDeployed)}, nil
		}
	case engine.ComposeDown:
		// A down runs in the deployed project's directory. Without it, the request's files, or none, are staged.
		if !deployed || req.NoFiles {
			if err := writeDir(d.stage, req.Files); err != nil {
				return nodeproto.ComposeResult{}, err
			}
			dir = d.stage
		}
	}
	result, err = n.run(ctx, req, d, dir)
	if err != nil || result.Exit != 0 {
		return result, err
	}
	if down, ok := req.command.(engine.ComposeDown); ok && (down.Volumes || down.Forget) {
		// The project and its volumes are gone, or the app is removed, so it is no longer Kedgr's here, and its files and
		// .env do not outlive it.
		if err := fsretry.RemoveAll(d.project); err != nil {
			return nodeproto.ComposeResult{}, err
		}
	}
	return result, nil
}

// up installs req's files as the project's directory and runs Compose up there; an install runs nothing. The directory
// it replaces stays as P.prev until up exits 0; any other ending puts it back, or, for a first up, leaves no directory.
func (n *node) up(ctx context.Context, req composeRequest, d projectDirs, deployed bool) (result nodeproto.ComposeResult, err error) {
	defer removeTransient(d.next, &err)
	if err := writeDir(d.next, req.Files); err != nil {
		return nodeproto.ComposeResult{}, err
	}
	if err := fsretry.RemoveAll(d.prev); err != nil {
		return nodeproto.ComposeResult{}, err
	}
	if deployed {
		if err := fsretry.Rename(d.project, d.prev); err != nil {
			return nodeproto.ComposeResult{}, err
		}
	}
	if err := fsretry.Rename(d.next, d.project); err != nil {
		return nodeproto.ComposeResult{}, errors.Join(err, restore(d, deployed))
	}
	if _, install := req.command.(engine.ComposeInstall); !install {
		result, err = n.run(ctx, req, d, d.project)
	}
	if err != nil || result.Exit != 0 {
		if rerr := restore(d, deployed); rerr != nil {
			return nodeproto.ComposeResult{}, rerr
		}
		return result, err
	}
	// Compose up exited 0: the new files are the project's. A P.prev the node cannot remove would be put back at the
	// next start, so the up reports a failure instead of a success that start would undo.
	if err := fsretry.RemoveAll(d.prev); err != nil {
		return nodeproto.ComposeResult{}, err
	}
	return result, nil
}

// restore undoes an up that did not succeed: the candidate directory goes, and P.prev, when the up replaced one, is the
// project's directory again.
func restore(d projectDirs, deployed bool) error {
	if err := fsretry.RemoveAll(d.project); err != nil {
		return err
	}
	if !deployed {
		return nil
	}
	return fsretry.Rename(d.prev, d.project)
}

// run runs req in dir, with its override files and registry auth written to P.run for this run alone.
func (n *node) run(ctx context.Context, req composeRequest, d projectDirs, dir string) (nodeproto.ComposeResult, error) {
	run := engine.ComposeRun{Project: req.Project, Dir: dir, Command: req.command, NoFiles: req.NoFiles}
	if len(req.Extra) > 0 || len(req.DockerConfig) > 0 {
		if err := writeDir(d.run, nil); err != nil {
			return nodeproto.ComposeResult{}, err
		}
	}
	if len(req.Extra) > 0 {
		extra := filepath.Join(d.run, "extra")
		if err := writeDir(extra, req.Extra); err != nil {
			return nodeproto.ComposeResult{}, err
		}
		for _, f := range req.Extra {
			run.Files = append(run.Files, filepath.Join(extra, filepath.FromSlash(f.Name)))
		}
	}
	if len(req.DockerConfig) > 0 {
		auth := filepath.Join(d.run, "auth")
		if err := writeDir(auth, []nodeproto.ComposeFile{{Name: "config.json", Data: req.DockerConfig}}); err != nil {
			return nodeproto.ComposeResult{}, err
		}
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
	return nodeproto.ComposeResult{Stdout: stdout, Stderr: stderr}, nil
}

// isDeployed reports whether p, a project's entry under the Compose root, is a deployed project's directory. An entry
// that is not a directory, a symlink included, is errComposeEntry; an Lstat error other than not-exist is returned.
func isDeployed(p string) (bool, error) {
	info, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, errComposeEntry
	}
	return true, nil
}

// removeTransient removes dir, a directory of one request, and reports a failure in *err when nothing else failed.
func removeTransient(dir string, err *error) {
	if rerr := fsretry.RemoveAll(dir); rerr != nil && *err == nil {
		*err = rerr
	}
}

// sweepComposeRoot clears what a node stopped during a request left in root, as the comment on runCompose says: P.prev
// becomes P again, and P.stage, P.run and P.next are removed. Other entries stay.
func sweepComposeRoot(root string) error {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		project, suffix, ok := strings.Cut(e.Name(), ".")
		if !ok || !engine.ValidComposeProject(project) {
			continue
		}
		d := dirsOf(root, project)
		switch suffix {
		case "prev":
			errs = append(errs, restore(d, true))
		case "stage", "run", "next":
			errs = append(errs, fsretry.RemoveAll(filepath.Join(root, e.Name())))
		}
	}
	return errors.Join(errs...)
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
