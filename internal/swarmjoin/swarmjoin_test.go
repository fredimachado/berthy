package swarmjoin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kedgr/internal/keywrap"
	"kedgr/internal/setup"
)

type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "pipe"} }

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	a, b := net.Pipe()
	select {
	case l.conns <- b:
		return a, nil
	case <-l.done:
	case <-ctx.Done():
	}
	// No server accepted the pair on these paths.
	_ = a.Close()
	_ = b.Close()
	return nil, errors.New("pipe dial canceled")
}

type dockerCall struct {
	method, path string
	body         []byte
}

func fakeDocker(t *testing.T, calls chan<- dockerCall) *Client {
	t.Helper()
	l := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		calls <- dockerCall{r.Method, r.URL.RequestURI(), body}
		if r.Method == "GET" && r.URL.Path == "/swarm" {
			_, _ = io.WriteString(w, `{"Version":{"Index":7},"Spec":{"Name":"kept"},"JoinTokens":{"Worker":"SWMTKN-1-test-worker","Manager":"SWMTKN-1-test-manager"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	if err := s.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	return New(l.dial)
}

func mustKey(t *testing.T, path string) []byte {
	t.Helper()
	pub, err := JoinKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keywrap.ParsePublicLine(pub); err != nil {
		t.Fatal("join-key returned more than a public line", err)
	}
	return pub
}

func wantGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("join key survived its run", err)
	}
}

func takeCall(t *testing.T, calls <-chan dockerCall) dockerCall {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(30 * time.Second):
		t.Fatal("Docker request was not observed")
		return dockerCall{}
	}
}

func TestSwarmJoinCommitsOnlyACompleteValue(t *testing.T) {
	for _, ending := range []string{"", "\n", "\r\n"} {
		t.Run("complete"+strings.ReplaceAll(ending, "\n", "LF"), func(t *testing.T) {
			calls := make(chan dockerCall, 16)
			c := fakeDocker(t, calls)
			path := filepath.Join(t.TempDir(), "join.key")
			pub := bytes.TrimSuffix(mustKey(t, path), []byte("\n"))
			wrapped, err := c.JoinToken(t.Context(), "worker", strings.NewReader(string(pub)+ending+setup.ClusterSecretEnd))
			if err != nil {
				t.Fatal(err)
			}
			if call := takeCall(t, calls); call.method != "GET" || call.path != "/swarm" {
				t.Fatal("join-token did not read the manager")
			}
			wire := append(bytes.TrimSuffix(wrapped, []byte("\n")), []byte(ending+setup.ClusterSecretEnd)...)
			if err := c.Join(t.Context(), path, "10.0.0.2", "10.0.0.1", bytes.NewReader(wire)); err != nil {
				t.Fatal(err)
			}
			wantGone(t, path)
			call := takeCall(t, calls)
			var body struct {
				ListenAddr, AdvertiseAddr, DataPathAddr, JoinToken string
				RemoteAddrs                                        []string
			}
			if err := json.Unmarshal(call.body, &body); err != nil {
				t.Fatal(err)
			}
			if call.method != "POST" || call.path != "/swarm/join" || body.JoinToken != "SWMTKN-1-test-worker" || body.ListenAddr != "10.0.0.2" || body.AdvertiseAddr != "10.0.0.2" || body.DataPathAddr != "10.0.0.2" || len(body.RemoteAddrs) != 1 || body.RemoteAddrs[0] != "10.0.0.1:2377" {
				t.Fatal("join request did not preserve the addresses and token")
			}
		})
	}
	for _, kind := range []string{"no marker", "truncated", "truncated with marker", "embedded newline", "extra newline", "extra marker", "after marker"} {
		t.Run(kind, func(t *testing.T) {
			calls := make(chan dockerCall, 16)
			c := fakeDocker(t, calls)
			path := filepath.Join(t.TempDir(), "join.key")
			pub := mustKey(t, path)
			wrapped, err := keywrap.WrapSecret(pub, []byte("SWMTKN-1-test-worker"))
			if err != nil {
				t.Fatal(err)
			}
			wire := bytes.Clone(wrapped)
			switch kind {
			case "truncated":
				wire = wire[:len(wire)/2]
			case "truncated with marker":
				wire = append(wire[:len(wire)/2], 0)
			case "embedded newline":
				wire = append(append(bytes.Clone(wire[:30]), '\n'), wire[30:]...)
				wire = append(wire, 0)
			case "extra newline":
				wire = append(wire, '\n', 0)
			case "extra marker":
				wire = append(wire, 0, 0)
			case "after marker":
				wire = append(wire, 0, 'x')
			}
			if err := c.Join(t.Context(), path, "10.0.0.2", "10.0.0.1", bytes.NewReader(wire)); err == nil {
				t.Fatal("incomplete input accepted")
			}
			wantGone(t, path)
			if len(calls) != 0 {
				t.Fatal("invalid input reached Docker")
			}
			if _, err := c.JoinToken(t.Context(), "worker", bytes.NewReader(pub)); err == nil || len(calls) != 0 {
				t.Fatal("join-token acted without a marker")
			}
		})
	}
}

func TestJoinKeyLivesOneRun(t *testing.T) {
	calls := make(chan dockerCall, 16)
	c := fakeDocker(t, calls)
	path := filepath.Join(t.TempDir(), "join.key")
	old := mustKey(t, path)
	pub := mustKey(t, path)
	if bytes.Equal(old, pub) {
		t.Fatal("join-key reused an aborted run's key")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 && os.PathSeparator != '\\' {
		t.Fatal("join key is accessible to other users")
	}
	stale, err := keywrap.WrapSecret(old, []byte("SWMTKN-1-test-worker"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Join(t.Context(), path, "10.0.0.2", "10.0.0.1", bytes.NewReader(append(stale, 0))); err == nil {
		t.Fatal("a prior run's answer was accepted")
	}
	wantGone(t, path)
	if len(calls) != 0 {
		t.Fatal("stale answer reached Docker")
	}
	pub = mustKey(t, path)
	wrapped, err := c.JoinToken(t.Context(), "manager", bytes.NewReader(append(pub, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Join(t.Context(), path, "10.0.0.2", "10.0.0.1", bytes.NewReader(append(wrapped, 0))); err != nil {
		t.Fatal(err)
	}
	wantGone(t, path)
	if err := c.Join(t.Context(), path, "10.0.0.2", "10.0.0.1", bytes.NewReader(append(wrapped, 0))); err == nil {
		t.Fatal("consumed join key was reused")
	}
	takeCall(t, calls)
	if call := takeCall(t, calls); !bytes.Contains(call.body, []byte(`"JoinToken":"SWMTKN-1-test-manager"`)) {
		t.Fatal("manager join did not use the manager token")
	}
}

func TestSwarmMaintenance(t *testing.T) {
	calls := make(chan dockerCall, 16)
	c := fakeDocker(t, calls)
	for _, role := range []string{"worker", "manager"} {
		if err := c.Rotate(t.Context(), role); err != nil {
			t.Fatal(err)
		}
		takeCall(t, calls)
		call := takeCall(t, calls)
		flag := "rotateWorkerToken"
		if role == "manager" {
			flag = "rotateManagerToken"
		}
		if call.method != "POST" || call.path != "/swarm/update?version=7&"+flag+"=true" || string(call.body) != `{"Name":"kept"}` {
			t.Fatal("rotation did not preserve the Swarm spec and version")
		}
	}
	if err := c.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	if call := takeCall(t, calls); call.method != "POST" || call.path != "/swarm/leave" {
		t.Fatal("leave used force or the wrong endpoint")
	}
	if err := c.Rotate(t.Context(), "bogus"); err == nil || len(calls) != 0 {
		t.Fatal("invalid role reached Docker")
	}
	broken := New(func(context.Context) (net.Conn, error) {
		return nil, errors.New("SWMTKN-1-private diagnostic")
	})
	if err := broken.Leave(t.Context()); err == nil || strings.Contains(err.Error(), "SWMTKN") {
		t.Fatal("Docker diagnostic was exposed")
	}
}
