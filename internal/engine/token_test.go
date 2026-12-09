package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logs"
	"kedgr/internal/nodeproto"
)

var nodeToken = []byte("the node token \x00\xff")

// headerNode is a fake node on a pipe listener that answers one call of each HTTP sender, and records each request's
// method, path and Authorization values.
type headerNode struct {
	mu   sync.Mutex
	seen []string
}

func (n *headerNode) requests() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.seen)
}

func serveHeaderNode(t *testing.T, l *pipeListener) *headerNode {
	n := &headerNode{}
	serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.seen = append(n.seen, r.Method+" "+r.URL.Path+" ["+strings.Join(r.Header.Values("Authorization"), ",")+"]")
		n.mu.Unlock()
		switch r.URL.Path {
		case "/v1.44/info":
			io.WriteString(w, `{}`) //nolint:errcheck // The client's decode determines the result.
		case "/v1.44/containers/create":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"Id":"x"}`) //nolint:errcheck // The client's decode determines the result.
		case "/v1.44/containers/c1/json":
			io.WriteString(w, `{"Config":{"Tty":false}}`) //nolint:errcheck // The client's decode determines the result.
		case nodeproto.ComposePath:
			io.WriteString(w, `{"exit":0,"stdout":null,"stderr":null}`) //nolint:errcheck // The client's decode determines the result.
		case "/v1.44/events", "/v1.44/containers/c1/logs":
			w.WriteHeader(http.StatusOK)
		case "/v1.44/containers/c1/attach":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n") //nolint:errcheck // The client's handshake read determines the result.
			conn.Close()                                                                                 //nolint:errcheck // The stream ends here.
		default:
			http.NotFound(w, r)
		}
	}))
	return n
}

// callEverySender makes one call through each HTTP sender of the engine's client: get, sendRequest, openEvents (finite and
// live), Open with follow, upgrade, and RunCompose, which the agent's own Host without a Compose answers sending nothing.
func callEverySender(ctx context.Context, h *daemon) error {
	if _, err := h.Info(ctx); err != nil {
		return err
	}
	if _, err := h.CreateContainer(ctx, "web", json.RawMessage(`{"Image":"x"}`)); err != nil {
		return err
	}
	if _, _, err := h.LastContainerExitCode(ctx, "c1", time.Unix(1, 0), time.Unix(2, 0)); err != nil {
		return err
	}
	live, err := h.Events(ctx, time.Time{}, EventFilter{})
	if err != nil {
		return err
	}
	live.Close() //nolint:errcheck // The open determines the result.
	rc, _, err := h.Open(ctx, "c1", logs.OpenOptions{Follow: true})
	if err != nil {
		return err
	}
	rc.Close() //nolint:errcheck // The open determines the result.
	out, _, _, err := h.Attach(ctx, "c1", false)
	if err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_, _, err = h.RunCompose(ctx, ComposeRun{Project: "shop", Command: ComposeDown{}, NoFiles: true})
	if h.token == nil && errors.Is(err, errComposeUnavailable) {
		return nil
	}
	return err
}

// Every request of a remote host carries the node token, once, as a bearer token; the same calls on the agent's own host
// carry none.
func TestRemoteRequestsCarryTheToken(t *testing.T) {
	want := []string{"GET /v1.44/info", "POST /v1.44/containers/create", "GET /v1.44/events", "GET /v1.44/events",
		"GET /v1.44/containers/c1/json", "GET /v1.44/containers/c1/logs", "POST /v1.44/containers/c1/attach"}
	for _, tc := range []struct {
		name string
		host func(dialFunc) *daemon
		auth string
		more []string // the requests only this host sends
	}{
		{"remote", func(d dialFunc) *daemon { return newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, d) }, "Bearer " + base64.RawURLEncoding.EncodeToString(nodeToken), []string{"POST " + nodeproto.ComposePath}},
		{"local", func(d dialFunc) *daemon { return &daemon{client: dialClient(d)} }, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newPipeListener()
				n := serveHeaderNode(t, l)
				h := tc.host(l.connect)
				t.Cleanup(h.http.CloseIdleConnections)
				if err := callEverySender(t.Context(), h); err != nil {
					t.Fatal(err)
				}
				var expected []string
				for _, r := range append(slices.Clone(want), tc.more...) {
					expected = append(expected, r+" ["+tc.auth+"]")
				}
				if got := n.requests(); !slices.Equal(got, expected) {
					t.Fatalf("requests\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(expected, "\n"))
				}
			})
		})
	}
}

// A remote call logged at debug level writes nothing of the token.
func TestDockerDebugLogHasNoToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newPipeListener()
		serveHeaderNode(t, l)
		h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
		t.Cleanup(h.http.CloseIdleConnections)
		var out bytes.Buffer
		if err := callEverySender(dockerDebugContext(t.Context(), &out, slog.LevelDebug), h); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "docker call") {
			t.Fatalf("no debug records: %q", out.String())
		}
		for _, leak := range []string{string(nodeToken), base64.RawURLEncoding.EncodeToString(nodeToken), "Bearer", "Authorization"} {
			if strings.Contains(out.String(), leak) {
				t.Fatalf("the debug log holds %q: %s", leak, out.String())
			}
		}
	})
}
