package node

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"

	"kedgr/internal/engine"
	"kedgr/internal/metrics"
	"kedgr/internal/nodeproto"
)

// DialFunc opens a connection to the node's Docker socket.
type DialFunc func(ctx context.Context) (net.Conn, error)

// Handler serves one node: token check, then HelloPath, HostPath, ComposePath (4d), or a Docker request matched against
// the allowlist. composeRoot is nodeproto.ComposeRoot in production and a temp dir in tests.
func Handler(f File, allow nodeproto.Allowlist, docker DialFunc, host metrics.HostReader, compose engine.Compose, composeRoot string) http.Handler {
	_ = compose // 4d runs Compose; until then a Compose request is not a route
	// Every request to Docker gets its own connection, so nothing stays open on the socket between requests.
	transport := &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return docker(ctx) },
		DisableKeepAlives: true,
		// The proxy forwards bytes as Docker sent them; the transport must not ask for or undo compression.
		DisableCompression: true,
	}
	n := &node{digest: []byte(f.TokenDigest), allow: allow, docker: transport, host: host, composeRoot: composeRoot}
	n.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", "docker", "docker"
			r.Out.Header.Del("Authorization")
		},
		Transport:     transport,
		FlushInterval: -1,
	}
	return n
}

type node struct {
	digest []byte
	allow  nodeproto.Allowlist
	// docker sends the node's own requests to Docker, one round trip each: it follows no redirect.
	docker http.RoundTripper
	// hostMu lets one HostPath request read host at a time: metrics' LinuxHost keeps CPU counters between samples.
	hostMu sync.Mutex
	host   metrics.HostReader
	proxy  *httputil.ReverseProxy
	// composeRoot holds a directory for each Compose project deployed on this node, which makes its objects Kedgr's.
	composeRoot string
}

func (n *node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !n.authorized(r) {
		refuse(w, http.StatusUnauthorized, nodeproto.FaultToken)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.EscapedPath() == nodeproto.HelloPath && r.URL.RawQuery == "":
		n.hello(w, r)
		return
	case r.Method == http.MethodGet && r.URL.EscapedPath() == nodeproto.HostPath && r.URL.RawQuery == "":
		writeJSON(w, http.StatusOK, n.readHost(r.Context()))
		return
	}
	route, id, ok := n.allow.Match(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, upgrades(r))
	if !ok || formBody(r) {
		refuse(w, http.StatusForbidden, nodeproto.FaultRoute)
		return
	}
	forward, err := n.scoped(r, route, id)
	if err != nil {
		answerUnscoped(w, err)
		return
	}
	n.proxy.ServeHTTP(w, forward)
}

// readHost reads one sample of the server, one request at a time.
func (n *node) readHost(ctx context.Context) metrics.Host {
	n.hostMu.Lock()
	defer n.hostMu.Unlock()
	return n.host.Read(ctx)
}

// authorized reports whether r carries exactly one Authorization header, "Bearer " and the node token in unpadded
// base64url, whose digest is the node's.
func (n *node) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	encoded, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok {
		return false
	}
	token, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(token) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(nodeproto.TokenDigest(token)), n.digest) == 1
}

// formBody reports whether Docker could read r's body as a form, or r's Content-Type does not parse. Docker's handlers
// call Go's Request.ParseForm, which puts a form body's values before the query's, so a form body could replace the
// parameters Match checked. ParseForm reads the media type even when a parameter is malformed, so any parse error counts.
func formBody(r *http.Request) bool {
	for _, v := range r.Header.Values("Content-Type") {
		media, _, err := mime.ParseMediaType(v)
		if err != nil || media == "application/x-www-form-urlencoded" || strings.HasPrefix(media, "multipart/") {
			return true
		}
	}
	return false
}

// upgrades reports whether r asks to switch protocols, by an Upgrade header or an upgrade token in Connection.
func upgrades(r *http.Request) bool {
	if len(r.Header.Values("Upgrade")) > 0 {
		return true
	}
	for _, v := range r.Header.Values("Connection") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// hello answers the node's protocol and the Swarm node ID of its daemon. When Docker cannot be read, or names no Swarm
// node, it answers 502 with an empty body, so a Hello always names a node.
func (n *node) hello(w http.ResponseWriter, r *http.Request) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://docker/v1.44/info", nil)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	resp, err := n.docker.RoundTrip(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	var info struct{ Swarm struct{ NodeID string } }
	if resp.StatusCode != http.StatusOK || !decodeOne(resp.Body, &info) || info.Swarm.NodeID == "" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nodeproto.Hello{Protocol: nodeproto.Protocol, NodeID: info.Swarm.NodeID})
}

// decodeOne decodes r into v and reports whether r held exactly that one JSON value, with only whitespace after it.
func decodeOne(r io.Reader, v any) bool {
	dec := json.NewDecoder(r)
	return dec.Decode(v) == nil && dec.Decode(&json.RawMessage{}) == io.EOF
}

func refuse(w http.ResponseWriter, status int, fault nodeproto.Fault) {
	writeJSON(w, status, nodeproto.ErrorBody{Fault: fault})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	//nolint:errcheck // the status is written; a client that stops reading loses only this answer
	json.NewEncoder(w).Encode(v)
}
