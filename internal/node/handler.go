package node

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"

	"kedgr/internal/engine"
	"kedgr/internal/logctx"
	"kedgr/internal/metrics"
	"kedgr/internal/nodeproto"
)

// DialFunc opens a connection to the node's Docker socket.
type DialFunc func(ctx context.Context) (net.Conn, error)

// Handler serves one node: token check, then HelloPath, HostPath, ComposePath, or a Docker request matched against the
// allowlist. composeRoot is nodeproto.ComposeRoot in production and a temp dir in tests. compose runs Compose against the
// node's Docker socket: its Command, or ["docker","compose"] when it names none. Handler recovers what a node stopped
// during a Compose request left under composeRoot before it returns, so before the node serves. When it cannot, it
// returns errComposeSweep and no handler: the node must not serve with ownership recovery did not settle.
func Handler(f File, allow nodeproto.Allowlist, docker DialFunc, host metrics.HostReader, compose engine.Compose, composeRoot string) (http.Handler, error) {
	if err := sweepComposeRoot(composeRoot); err != nil {
		return nil, err
	}
	if len(compose.Command) == 0 {
		compose.Command = []string{"docker", "compose"}
	}
	compose.Host = "unix://" + f.DockerSocket
	// Every request to Docker gets its own connection, so nothing stays open on the socket between requests.
	// MaxIdleConnsPerHost < 0 closes each connection after its answer without sending Connection: close, which would
	// make Docker's HTTP server skip draining an unread request body and reset the connection before the proxy reads
	// the response.
	transport := &http.Transport{
		DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return docker(ctx) },
		MaxIdleConnsPerHost: -1,
		// The proxy forwards bytes as Docker sent them; the transport must not ask for or undo compression.
		DisableCompression: true,
	}
	n := &node{digest: []byte(f.TokenDigest), allow: allow, docker: transport, host: host, composeRoot: composeRoot, composer: compose}
	n.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", "docker", "docker"
			r.Out.Header.Del("Authorization")
		},
		Transport:     transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			// The proxy closes Docker's connection when this hook fails, but not when it refuses a switch itself: a 101 to
			// anything but the tcp the node asked for ends here.
			if resp.StatusCode == http.StatusSwitchingProtocols && (!switchesToTCP(resp.Request.Header) || !switchesToTCP(resp.Header)) {
				return errUpgradeMismatch
			}
			logAnswer(resp.Request, resp.StatusCode)
			if resp.StatusCode != http.StatusSwitchingProtocols {
				// A 101's body is the bridged stream, which the proxy needs as it is.
				resp.Body = &cutBody{ReadCloser: resp.Body, r: resp.Request}
			}
			return nil
		},
		// The proxy logs a failed copy with its error's text, which can hold what Docker sent; cutBody logs a fixed line.
		ErrorLog: log.New(io.Discard, "", 0),
		// The default handler logs the transport's error text; the node logs a fixed line instead.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			logUnreachable(r)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	return n, nil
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
	// composeRoot holds a committed directory for each Compose project deployed on this node, which makes its objects
	// Kedgr's.
	composeRoot  string
	composer     engine.Compose
	composeLocks composeLocks
}

func (n *node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !n.authorized(r) {
		refuse(w, r, http.StatusUnauthorized, nodeproto.FaultToken)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.EscapedPath() == nodeproto.HelloPath && r.URL.RawQuery == "":
		n.hello(w, withRoute(r, nodeproto.HelloPath[1:]))
		return
	case r.Method == http.MethodGet && r.URL.EscapedPath() == nodeproto.HostPath && r.URL.RawQuery == "":
		writeJSON(w, http.StatusOK, n.readHost(r.Context()))
		logAnswer(withRoute(r, nodeproto.HostPath[1:]), http.StatusOK)
		return
	case r.Method == http.MethodPost && r.URL.EscapedPath() == nodeproto.ComposePath && r.URL.RawQuery == "":
		n.compose(w, withRoute(r, nodeproto.ComposePath[1:]))
		return
	}
	upgrade, tcp := upgrades(r)
	route, id, ok := n.allow.Match(r.Method, r.URL.EscapedPath(), r.URL.RawQuery, upgrade)
	if !ok {
		refuse(w, r, http.StatusForbidden, nodeproto.FaultRoute)
		return
	}
	r = withRoute(r, routeName(route))
	if formBody(r) || (upgrade && !tcp) {
		refuse(w, r, http.StatusForbidden, nodeproto.FaultRoute)
		return
	}
	forward, err := n.scoped(r, route, id)
	if err != nil {
		answerUnscoped(w, r, err)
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

// errUpgradeMismatch is Docker switching to a protocol the node did not ask for.
var errUpgradeMismatch = errors.New("node: Docker switched to another protocol")

// upgrades reports whether r asks to switch protocols, by an Upgrade header or an upgrade token in Connection, and
// whether it asks for exactly tcp: one Upgrade value, tcp in any case. Docker's attach switches only to tcp.
func upgrades(r *http.Request) (upgrade, tcp bool) {
	values := r.Header.Values("Upgrade")
	return len(values) > 0 || connectionUpgrade(r.Header), len(values) == 1 && isTCP(values[0])
}

// connectionUpgrade reports whether h's Connection holds the upgrade token.
func connectionUpgrade(h http.Header) bool {
	for _, v := range h.Values("Connection") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// switchesToTCP reports whether h switches to tcp and nothing else: Connection holds the upgrade token and Upgrade has
// exactly one value, tcp in any case. The proxy reads only the first Upgrade value, so a second one must not pass.
func switchesToTCP(h http.Header) bool {
	values := h.Values("Upgrade")
	return connectionUpgrade(h) && len(values) == 1 && isTCP(values[0])
}

// isTCP reports whether v is "tcp" in any case. HTTP compares protocol names without regard to case; three bytes rule out
// a Unicode fold.
func isTCP(v string) bool { return len(v) == 3 && strings.EqualFold(v, "tcp") }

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
		logUnreachable(r)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	var info struct{ Swarm struct{ NodeID string } }
	if resp.StatusCode != http.StatusOK || !decodeOne(resp.Body, &info) || info.Swarm.NodeID == "" {
		logUnreachable(r)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nodeproto.Hello{Protocol: nodeproto.Protocol, NodeID: info.Swarm.NodeID})
	logAnswer(r, http.StatusOK)
}

// decodeOne decodes r into v and reports whether r held exactly that one JSON value, with only whitespace after it.
func decodeOne(r io.Reader, v any) bool {
	dec := json.NewDecoder(r)
	return dec.Decode(v) == nil && dec.Decode(&json.RawMessage{}) == io.EOF
}

// refuse answers a refusal the node makes and logs one line: the fault, the method and, once a route matched, the route's
// segments. It never logs a path ID, a body, a header or the token.
func refuse(w http.ResponseWriter, r *http.Request, status int, fault nodeproto.Fault) {
	attrs := []any{"fault", string(fault), "method", methodName(r.Method)}
	if route, ok := r.Context().Value(routeKey{}).(string); ok {
		attrs = append(attrs, "route", route)
	}
	logctx.From(r.Context(), nil).Warn("node refused a request", attrs...)
	writeJSON(w, status, nodeproto.ErrorBody{Fault: fault})
}

// methodName is method as the node logs it: HTTP allows any token as a method, so only the methods the node knows are
// logged by name, and any other as "other".
func methodName(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete:
		return method
	}
	return "other"
}

// routeKey carries the name of the route a request matched, or of the node's own endpoint, in its context.
type routeKey struct{}

// withRoute is r carrying the route name for its log lines.
func withRoute(r *http.Request, name string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), routeKey{}, name))
}

// routeName is the route's version and segments, with "{id}" standing for the object: never the request's own path.
func routeName(route nodeproto.Route) string {
	if route.Version == "" {
		return strings.Join(route.Path, "/")
	}
	return route.Version + "/" + strings.Join(route.Path, "/")
}

// logAnswer logs an answer the node gave or forwarded, at debug level: the method, the route and the status.
func logAnswer(r *http.Request, status int) {
	route, _ := r.Context().Value(routeKey{}).(string) // set on every request the node answers past the match
	logctx.From(r.Context(), nil).Debug("node answered a request", "method", methodName(r.Method), "route", route, "status", status)
}

// cutBody is a Docker answer's body that logs, once and in fixed text, a read that fails after the headers.
type cutBody struct {
	io.ReadCloser
	r    *http.Request
	once sync.Once
}

func (b *cutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
		b.once.Do(func() {
			route, _ := b.r.Context().Value(routeKey{}).(string) // set on every request the node forwards
			logctx.From(b.r.Context(), nil).Warn("node lost Docker's answer midway", "method", methodName(b.r.Method), "route", route)
		})
	}
	return n, err
}

// logUnreachable logs that Docker could not be read for a request, in fixed text: the transport's error can name the path.
func logUnreachable(r *http.Request) {
	route, _ := r.Context().Value(routeKey{}).(string) // set on every request the node answers past the match
	logctx.From(r.Context(), nil).Warn("node cannot read Docker", "method", methodName(r.Method), "route", route)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	//nolint:errcheck // the status is written; a client that stops reading loses only this answer
	json.NewEncoder(w).Encode(v)
}
