package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/nodeproto"
	"kedgr/internal/strictjson"
)

// fakeComposeNode is a kedgr node's Compose endpoint: it decodes each request strictly, keeps it, and answers with answer.
type fakeComposeNode struct {
	mu     sync.Mutex
	got    []nodeproto.ComposeRequest
	bodies [][]byte
	answer func(w http.ResponseWriter, body []byte)
}

func (n *fakeComposeNode) requests() []nodeproto.ComposeRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.got)
}

// remoteComposeHost is a registered server's Host whose node is n, with the token "node token".
func remoteComposeHost(t *testing.T, n *fakeComposeNode) Host {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body) //nolint:errcheck // A cut body fails the strict decode below.
		if r.Method != http.MethodPost || r.URL.Path != nodeproto.ComposePath || r.Header.Get("Authorization") != bearer([]byte("node token")) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var req nodeproto.ComposeRequest
		if strictjson.Unmarshal(body, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n.mu.Lock()
		n.got = append(n.got, req)
		n.bodies = append(n.bodies, body)
		n.mu.Unlock()
		n.answer(w, body)
	}))
	t.Cleanup(srv.Close)
	return newRemoteHost(Remote{NodeID: "n2", Token: []byte("node token")}, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})
}

// answerResult answers every request with r.
func answerResult(r nodeproto.ComposeResult) func(http.ResponseWriter, []byte) {
	return func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(r) //nolint:errcheck // The test reads what the Host made of it.
	}
}

// remoteProject writes a project directory, an override file and a registry auth directory, and answers the run that
// names them.
func remoteProject(t *testing.T) (ComposeRun, map[string]string) {
	t.Helper()
	dir, other, auth := t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string]string{"compose.yaml": "services: {}\n", ".env": "PASSWORD='env-secret-value'\n", "s.txt": "file secret", "data/seed.sql": "seed"}
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pins := filepath.Join(other, "pins.yaml")
	if err := os.WriteFile(pins, []byte("services: {web: {image: a@sha256:1}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(auth, "config.json"), []byte(`{"auths":{"reg.example":{"auth":"dXNlcjpyZWctcGFzc3dvcmQ="}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return ComposeRun{Project: "shop-test-db", Dir: dir, Files: []string{pins}, Command: ComposeUp{Mode: UpReplace}, DockerConfig: auth}, files
}

// A registered server's Host sends a Compose command to its node with the project directory's regular files by relative
// name, each override file by its position and base name, and the auth config.json; Compose's output comes back as it is,
// and an exit status other than 0 is a *ComposeExitError with it (4d).
func TestRemoteComposeShipsTheProject(t *testing.T) {
	node := &fakeComposeNode{answer: answerResult(nodeproto.ComposeResult{Exit: 0, Stdout: []byte("up out"), Stderr: []byte("up err")})}
	h := remoteComposeHost(t, node)
	run, files := remoteProject(t)
	stdout, stderr, err := h.RunCompose(t.Context(), run)
	if err != nil || string(stdout) != "up out" || string(stderr) != "up err" {
		t.Fatalf("RunCompose: %q %q %v", stdout, stderr, err)
	}
	got := node.requests()
	if len(got) != 1 {
		t.Fatalf("node got %d requests", len(got))
	}
	req := got[0]
	if req.Project != "shop-test-db" || !reflect.DeepEqual(req.Command, nodeproto.ComposeCommand{Kind: "up", Mode: "replace"}) || req.NoFiles {
		t.Errorf("request %+v", req)
	}
	shipped := map[string]string{}
	for _, f := range req.Files {
		shipped[f.Name] = string(f.Data)
	}
	if len(shipped) != len(files) || len(req.Files) != len(files) {
		t.Errorf("files %v, want %v", shipped, files)
	}
	for name, data := range files {
		if shipped[name] != data {
			t.Errorf("file %s: %q, want %q", name, shipped[name], data)
		}
	}
	if len(req.Extra) != 1 || req.Extra[0].Name != "0-pins.yaml" || !strings.Contains(string(req.Extra[0].Data), "sha256:1") {
		t.Errorf("extra %+v", req.Extra)
	}
	if !strings.Contains(string(req.DockerConfig), "dXNlcjpyZWctcGFzc3dvcmQ=") {
		t.Errorf("docker config %q", req.DockerConfig)
	}

	node.answer = answerResult(nodeproto.ComposeResult{Exit: 3, Stdout: []byte("o"), Stderr: []byte("failed")})
	_, stderr, err = h.RunCompose(t.Context(), ComposeRun{Project: "shop-test-db", Dir: t.TempDir(), Command: ComposeDown{Forget: true}, NoFiles: true})
	var exit *ComposeExitError
	if !errors.As(err, &exit) || exit.Code != 3 || string(stderr) != "failed" {
		t.Fatalf("a failed run: %q %v", stderr, err)
	}
	if last := node.requests()[1]; !last.NoFiles || len(last.Files) != 0 || !reflect.DeepEqual(last.Command, nodeproto.ComposeCommand{Kind: "down", Forget: true}) {
		t.Errorf("down request %+v", last)
	}
}

// A Compose result without an exit status is not a run that succeeded: a 200 whose exit is absent or null is an invalid
// answer, with no output and no *ComposeExitError (4d review F11).
func TestRemoteComposeNeedsAnExitStatus(t *testing.T) {
	for _, answer := range []string{`{}`, `{"exit":null,"stdout":"","stderr":""}`, `{"stdout":"b2s=","stderr":""}`} {
		node := &fakeComposeNode{answer: func(w http.ResponseWriter, _ []byte) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(answer)) //nolint:errcheck // The test reads the client's answer.
		}}
		h := remoteComposeHost(t, node)
		run, _ := remoteProject(t)
		stdout, stderr, err := h.RunCompose(t.Context(), run)
		var exit *ComposeExitError
		if err == nil || errors.As(err, &exit) || stdout != nil || stderr != nil {
			t.Errorf("answer %s: %q %q %v, want an invalid answer", answer, stdout, stderr, err)
		}
	}
}

// A node that cannot run Compose is "compose unavailable"; any other refusal is fixed text. Neither holds what the node
// sent, which here echoes the request: the .env and the registry auth never reach an error (R-S2).
func TestRemoteComposeRefusalHoldsNoSecret(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusServiceUnavailable, "compose unavailable"},
		{http.StatusInternalServerError, "kedgr node refused the Compose request with status 500"},
		{http.StatusBadRequest, "kedgr node refused the Compose request with status 400"},
	} {
		node := &fakeComposeNode{answer: func(w http.ResponseWriter, body []byte) {
			w.WriteHeader(tc.status)
			w.Write(body) //nolint:errcheck // The test checks that none of it reaches the error.
		}}
		h := remoteComposeHost(t, node)
		run, _ := remoteProject(t)
		stdout, stderr, err := h.RunCompose(t.Context(), run)
		if err == nil || err.Error() != tc.want || stdout != nil || stderr != nil {
			t.Errorf("status %d: %q %q %v, want %q", tc.status, stdout, stderr, err, tc.want)
		}
		for _, secret := range []string{"env-secret-value", "dXNlcjpyZWctcGFzc3dvcmQ=", "ZW52LXNlY3JldC12YWx1ZQ"} {
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("status %d: the error holds %q", tc.status, secret)
			}
		}
	}
}

// The agent's own Host runs the Compose UseCompose gave it, in the run's directory; without one it answers "compose
// unavailable" and runs nothing.
func TestInProcessRunComposeRunsTheConfiguredCompose(t *testing.T) {
	hosts := engineOf(dialClient(func(context.Context) (net.Conn, error) { return nil, errors.New("no daemon") }), "a").Hosts()
	h, err := hosts.Host(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := ComposeRun{Project: "shop-test-db", Dir: dir, Command: ComposePS{}}
	stdout, stderr, err := h.RunCompose(t.Context(), run)
	if err == nil || err.Error() != "compose unavailable" || stdout != nil || stderr != nil {
		t.Fatalf("without UseCompose: %q %q %v", stdout, stderr, err)
	}
	hosts.UseCompose(helperCompose())
	stdout, _, err = h.RunCompose(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args []string `json:"args"`
	}
	if json.Unmarshal(stdout, &got) != nil || !slices.Contains(got.Args, "ps") || !slices.Contains(got.Args, filepath.Join(dir, "compose.yaml")) {
		t.Fatalf("helper ran %s", stdout)
	}
}

// A remote Compose command waits past remoteHeaderTimeout (30 s) as long as its context is valid, and fails when its
// context ends (council L4 / B2).
func TestRemoteComposeWaitsPastTheStreamHeaderTimeout(t *testing.T) {
	t.Run("outlasts header timeout while context is valid", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const wait = remoteHeaderTimeout + 15*time.Second
			l := newPipeListener()
			serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				select {
				case <-time.After(wait):
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(nodeproto.ComposeResult{Exit: 0, Stdout: []byte("done")})
			}))
			h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
			t.Cleanup(h.http.CloseIdleConnections)
			ctx, cancel := context.WithTimeout(t.Context(), 2*remoteHeaderTimeout)
			defer cancel()
			start := time.Now()
			stdout, stderr, err := h.RunCompose(ctx, ComposeRun{Project: "shop-test-db", Command: ComposeDown{}, NoFiles: true})
			elapsed := time.Since(start)
			if err != nil || string(stdout) != "done" || len(stderr) != 0 {
				t.Fatalf("RunCompose after %v: stdout=%q stderr=%q err=%v", elapsed, stdout, stderr, err)
			}
			if elapsed != wait {
				t.Errorf("elapsed = %v, want %v", elapsed, wait)
			}
		})
	})

	t.Run("fails when context ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const deadline = remoteHeaderTimeout + 10*time.Second
			l := newPipeListener()
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
			t.Cleanup(h.http.CloseIdleConnections)
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			start := time.Now()
			_, _, err := h.RunCompose(ctx, ComposeRun{Project: "shop-test-db", Command: ComposeDown{}, NoFiles: true})
			elapsed := time.Since(start)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v (after %v), want DeadlineExceeded", err, elapsed)
			}
			if elapsed != deadline {
				t.Errorf("elapsed = %v, want %v", elapsed, deadline)
			}
		})
	})
}
