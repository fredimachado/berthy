package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/metrics"
	"kedgr/internal/nodeproto"
	"kedgr/internal/strictjson"
)

var testToken = []byte("node token")

func bearer(token []byte) string { return "Bearer " + base64.RawURLEncoding.EncodeToString(token) }

// recorded is one request the fake Docker received.
type recorded struct {
	Method, URI string
	Header      http.Header
	Body        []byte
}

// fakeDocker is a Docker daemon on a loopback listener that records every request. It answers /v1.44/info with info,
// status and, when infoLocation is set, that Location header, and anything else with 200 and an empty object.
type fakeDocker struct {
	srv          *httptest.Server
	mu           sync.Mutex
	got          []recorded
	infoStatus   int
	info         string
	infoLocation string
}

func newFakeDocker(t *testing.T) *fakeDocker {
	t.Helper()
	d := &fakeDocker{infoStatus: http.StatusOK, info: `{"Name":"host-1","Swarm":{"NodeID":"abcdefghijklmnopqrstuvwxy"}}
`}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body) // a cut body shows in the recorded bytes, which the tests compare
		d.mu.Lock()
		d.got = append(d.got, recorded{r.Method, r.RequestURI, r.Header.Clone(), body})
		status, info, location := d.infoStatus, d.info, d.infoLocation
		d.mu.Unlock()
		if r.URL.Path == "/v1.44/info" {
			if location != "" {
				w.Header().Set("Location", location)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, info) // the test reads what the node made of it
			return
		}
		_, _ = io.WriteString(w, "{}") // the test reads what the node made of it
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeDocker) dial(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", d.srv.Listener.Addr().String())
}

func (d *fakeDocker) requests() []recorded {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recorded(nil), d.got...)
}

func (d *fakeDocker) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.got = nil
}

// fakeHost is a metrics.HostReader with a fixed sample.
type fakeHost struct{ sample metrics.Host }

func (h fakeHost) Read(context.Context) metrics.Host { return h.sample }

func newTestHandler(t *testing.T, dial DialFunc, host metrics.HostReader) http.Handler {
	t.Helper()
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	f := File{Listen: "127.0.0.1:7711", DockerSocket: DefaultDockerSocket, TokenDigest: nodeproto.TokenDigest(testToken)}
	return Handler(f, allow, dial, host, engine.Compose{}, t.TempDir())
}

// serve runs one request without a body through h and answers the recorded response.
func serve(h http.Handler, method, target string, header http.Header) *httptest.ResponseRecorder {
	return serveBody(h, method, target, header, nil)
}

// serveBody runs one request with body through h and answers the recorded response.
func serveBody(h http.Handler, method, target string, header http.Header, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, bytes.NewReader(body))
	for k, vs := range header {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func authorized() http.Header { return http.Header{"Authorization": {bearer(testToken)}} }

// fault decodes a refusal body strictly and answers its fault.
func fault(t *testing.T, w *httptest.ResponseRecorder) nodeproto.Fault {
	t.Helper()
	var body nodeproto.ErrorBody
	if err := strictjson.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("refusal body %q: %v", w.Body.String(), err)
	}
	return body.Fault
}

func TestNodeRefusesOtherTokens(t *testing.T) {
	docker := newFakeDocker(t)
	h := newTestHandler(t, docker.dial, fakeHost{})
	encoded := base64.RawURLEncoding.EncodeToString(testToken)
	for name, c := range map[string]struct {
		target string
		header http.Header
	}{
		"no header":                 {"/v1.44/containers/json", nil},
		"a wrong token":             {"/v1.44/containers/json", http.Header{"Authorization": {bearer([]byte("other token"))}}},
		"a token in the query":      {"/v1.44/containers/json?token=" + encoded, nil},
		"the token without Bearer":  {"/v1.44/containers/json", http.Header{"Authorization": {encoded}}},
		"the token padded":          {"/v1.44/containers/json", http.Header{"Authorization": {"Bearer " + base64.URLEncoding.EncodeToString(testToken)}}},
		"two Authorization headers": {"/v1.44/containers/json", http.Header{"Authorization": {bearer(testToken), bearer(testToken)}}},
		"an empty token":            {"/v1.44/containers/json", http.Header{"Authorization": {"Bearer "}}},
		"the hello without a token": {nodeproto.HelloPath, nil},
		"the host without a token":  {nodeproto.HostPath, nil},
	} {
		w := serve(h, "GET", c.target, c.header)
		if w.Code != http.StatusUnauthorized || fault(t, w) != nodeproto.FaultToken {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if got := docker.requests(); len(got) != 0 {
		t.Fatalf("Docker received %+v", got)
	}

	w := serve(h, "GET", "/v1.44/containers/json?all=1", authorized())
	if w.Code != http.StatusOK || w.Body.String() != "{}" {
		t.Fatalf("the right token: %d %s", w.Code, w.Body)
	}
	got := docker.requests()
	if len(got) != 1 || got[0].Method != "GET" || got[0].URI != "/v1.44/containers/json?all=1" {
		t.Fatalf("Docker received %+v", got)
	}
	if v, ok := got[0].Header["Authorization"]; ok {
		t.Fatalf("Docker received Authorization %q", v)
	}
	if v, ok := got[0].Header["Accept-Encoding"]; ok {
		t.Fatalf("Docker received Accept-Encoding %q, which the request did not carry", v)
	}
}

func TestNodeMatchesEscapedSegments(t *testing.T) {
	docker := newFakeDocker(t)
	h := newTestHandler(t, docker.dial, fakeHost{})
	for _, c := range []struct {
		method, target string
		header         http.Header
	}{
		{"GET", "/v1.44/swarm", nil},
		{"POST", "/v1.44/nodes/x/update", nil},
		{"GET", "/v1.44/secrets", nil},
		{"GET", "/v1.44/containers/x/archive", nil},
		{"GET", "/v1.44/containers/json?size=1", nil},
		{"GET", "/v1.44/containers/json?all=1&all=1", nil},
		{"GET", "/v1.44//containers/json", nil},
		{"GET", "/v1.44/containers/json/", nil},
		{"GET", "/v1.44/../containers/json", nil},
		{"GET", "/v1.44/%2e%2e/containers/json", nil},
		{"GET", "/v1.44/containers%2Fjson", nil},
		{"GET", "/v1.44/containers/a%2F..%2Fb/json", nil},
		{"GET", "/v1.44/images/a%2F..%2F..%2Fcontainers%2Fx/json", nil},
		{"GET", "/v1.40/containers/json", nil},
		{"GET", "/v1.44/version", nil},
		{"POST", "/v1.44/images/create?fromSrc=http://x", nil},
		{"GET", "/v1.44/containers/web.1.abc/json", http.Header{"Upgrade": {"tcp"}, "Connection": {"Upgrade"}}},
		{"GET", "/v1.44/containers/web.1.abc/json", http.Header{"Upgrade": {"tcp"}}},
		{"GET", "/v1.44/containers/web.1.abc/json", http.Header{"Connection": {"keep-alive, upgrade"}}},
		{"POST", nodeproto.ComposePath, nil},
		{"POST", nodeproto.HelloPath, nil},
	} {
		header := authorized()
		for k, vs := range c.header {
			header[k] = vs
		}
		w := serve(h, c.method, c.target, header)
		if w.Code != http.StatusForbidden || fault(t, w) != nodeproto.FaultRoute {
			t.Errorf("%s %s %v: %d %s", c.method, c.target, c.header, w.Code, w.Body)
		}
	}
	if got := docker.requests(); len(got) != 0 {
		t.Fatalf("Docker received %+v", got)
	}

	image := "/v1.44/images/registry%2Fteam%2Fapp@sha256:" + strings.Repeat("0123456789abcdef", 4) + "/json"
	w := serve(h, "GET", image, authorized())
	if w.Code != http.StatusOK {
		t.Fatalf("image inspect: %d %s", w.Code, w.Body)
	}
	if got := docker.requests(); len(got) != 1 || got[0].URI != image {
		t.Fatalf("Docker received %+v, want %s", got, image)
	}
}

func TestNodeAnswers502WhenDockerIsUnreachable(t *testing.T) {
	h := newTestHandler(t, func(context.Context) (net.Conn, error) { return nil, errors.New("no socket") }, fakeHost{})
	if w := serve(h, "GET", "/v1.44/containers/json", authorized()); w.Code != http.StatusBadGateway || w.Body.Len() != 0 {
		t.Fatalf("Docker unreachable: %d %q", w.Code, w.Body)
	}
}
