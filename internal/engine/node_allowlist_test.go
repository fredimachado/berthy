package engine_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/logs"
	"kedgr/internal/metrics"
	"kedgr/internal/node"
	"kedgr/internal/nodeproto"
)

// The names the rows use. allowContainer is a name the host sends; the fake Docker answers its inspect with allowFullID,
// which the node then forwards in its place. allowMissingVolume is the one volume Docker does not have.
const (
	allowContainer     = "web-1"
	allowVolume        = "data"
	allowMissingVolume = "fresh"
	allowDigest        = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var (
	allowFullID = strings.Repeat("ab", 32)
	allowExecID = strings.Repeat("cd", 32)
	allowLabels = map[string]string{"kedgr.project": "demo", "kedgr.environment": "lab"}
)

// allowDocker is a fake Docker that answers every request 200 with the smallest body its Host method reads: an inspect
// names the full ID and Kedgr's labels the node checks, a stream is empty, and an upgrade switches to tcp and ends when its
// input does. The one
// exception is the inspect of allowMissingVolume, which is Docker's 404, so CreateVolume creates it. apiVersion is what
// /version answers.
type allowDocker struct {
	mu         sync.Mutex
	apiVersion string
}

func (d *allowDocker) setAPIVersion(v string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.apiVersion = v
}

func (d *allowDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "tcp") {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n") //nolint:errcheck // The host's handshake read determines the result.
		// A stream with stdin ends, as a container's does, once its input ends; one without ends at once.
		if r.URL.Query().Get("stdin") == "1" || strings.HasPrefix(r.URL.Path, "/v1.44/exec/") {
			io.Copy(io.Discard, conn) //nolint:errcheck // The host's half-close or close ends the input either way.
		}
		conn.Close() //nolint:errcheck // The stream ends here.
		return
	}
	labels, _ := json.Marshal(allowLabels) //nolint:errcheck // A map of strings always marshals.
	segments := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(segments) > 0 && (segments[0] == "v1.44" || segments[0] == "v1.48") {
		segments = segments[1:]
	}
	last := segments[len(segments)-1]
	body := "{}"
	switch path := strings.Join(segments, "/"); {
	case path == "version":
		d.mu.Lock()
		body = fmt.Sprintf(`{"APIVersion":%q,"MinAPIVersion":"1.24"}`, d.apiVersion)
		d.mu.Unlock()
	case path == "info":
		body = `{"Swarm":{"NodeID":"n1"},"LoggingDriver":"json-file"}`
	case path == "containers/json" || path == "networks" || path == "images/json":
		body = `[]`
	case path == "volumes":
		body = `{"Volumes":[]}`
	case path == "events" || last == "logs" || (segments[0] == "exec" && last == "start"):
		body = ""
	case segments[0] == "containers" && last == "json":
		body = fmt.Sprintf(`{"Id":%q,"Config":{"Labels":%s,"Env":[]},"State":{"Running":true}}`, allowFullID, labels)
	case segments[0] == "containers" && last == "stats":
		body = `{"cpu_stats":{"cpu_usage":{"total_usage":1},"system_cpu_usage":2},"memory_stats":{"usage":1,"limit":2}}`
	case segments[0] == "containers" && last == "wait":
		body = `{"StatusCode":0}`
	case segments[0] == "containers" && last == "exec":
		body = fmt.Sprintf(`{"Id":%q}`, allowExecID)
	case path == "containers/create":
		body = fmt.Sprintf(`{"Id":%q}`, allowFullID)
	case segments[0] == "exec" && last == "json":
		body = fmt.Sprintf(`{"ID":%q,"ContainerID":%q,"Running":false,"ExitCode":0}`, allowExecID, allowFullID)
	case segments[0] == "volumes" && len(segments) == 2 && r.Method == http.MethodGet:
		name, err := url.PathUnescape(segments[1])
		if err != nil || name == allowMissingVolume {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"no such volume"}`) //nolint:errcheck // The host's decode determines the result.
			return
		}
		body = fmt.Sprintf(`{"Name":%q,"Driver":"local","Options":null,"Labels":%s}`, name, labels)
	case segments[0] == "networks" && len(segments) == 2:
		name, err := url.PathUnescape(segments[1])
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body = fmt.Sprintf(`{"Id":"n1","Name":%q,"Driver":"bridge","Scope":"local"}`, name)
	case segments[0] == "distribution":
		body = fmt.Sprintf(`{"Descriptor":{"Digest":%q}}`, allowDigest)
	case segments[0] == "images" && last == "json":
		body = fmt.Sprintf(`{"Id":%q}`, allowDigest)
	}
	io.WriteString(w, body) //nolint:errcheck // The host's decode determines the result.
}

// sentRequest is one request a host sent its node: what nodeproto's Match reads.
type sentRequest struct {
	method, path, query string
	upgrade             bool
}

func (s sentRequest) String() string {
	return fmt.Sprintf("%s %s?%s upgrade=%t", s.method, s.path, s.query, s.upgrade)
}

// recordingNode is node.Handler over allowDocker, behind a recorder of every request the host sends.
type recordingNode struct {
	mu   sync.Mutex
	sent []sentRequest
}

func (n *recordingNode) take() []sentRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	sent := n.sent
	n.sent = nil
	return sent
}

type allowHostSample struct{}

func (allowHostSample) Read(context.Context) metrics.Host { return metrics.Host{} }

// newRecordingNode serves node.Handler with routes over docker, and answers the remote Host that reaches it.
func newRecordingNode(t *testing.T, docker http.Handler, routes []nodeproto.Route) (*recordingNode, engine.Host) {
	t.Helper()
	dockerSrv := httptest.NewServer(docker)
	t.Cleanup(dockerSrv.Close)
	allow, err := nodeproto.NewAllowlist(routes)
	if err != nil {
		t.Fatal(err)
	}
	token := []byte("allowlist node token")
	dialDocker := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", dockerSrv.Listener.Addr().String())
	}
	f := node.File{Listen: "127.0.0.1:7711", DockerSocket: node.DefaultDockerSocket, TokenDigest: nodeproto.TokenDigest(token)}
	handler, err := node.Handler(f, allow, dialDocker, allowHostSample{}, engine.Compose{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingNode{}
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.sent = append(rec.sent, sentRequest{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery,
			upgrade: strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")})
		rec.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(nodeSrv.Close)
	h := engine.NewRemoteHostForTest(engine.Remote{NodeID: "n1", Token: token}, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", nodeSrv.Listener.Addr().String())
	})
	return rec, h
}

// allowRow is one Host method with one set of the options that change its requests.
type allowRow struct {
	method     string // the Host method the row calls
	name       string // the option set
	apiVersion string // what /version answers; "" is 1.47
	call       func(ctx context.Context, h engine.Host) error
}

// allowRows drives every Host method with every option that changes the request it sends (plan 3c).
func allowRows() []allowRow {
	since := time.Unix(1_700_000_000, 0)
	until := since.Add(time.Hour)
	spec := func(mounts string) json.RawMessage {
		labels, _ := json.Marshal(allowLabels) //nolint:errcheck // A map of strings always marshals.
		return json.RawMessage(fmt.Sprintf(`{"Image":"alpine:3.20","Labels":%s,"HostConfig":{"Mounts":[%s]}}`, labels, mounts))
	}
	images := map[string]string{
		"by tag":                   "alpine:3.20",
		"by digest":                "alpine@" + allowDigest,
		"with a registry and port": "127.0.0.1:5000/shop/web:v1",
	}
	auth := &engine.RegistryAuth{Username: "u", Password: "p", ServerAddress: "127.0.0.1:5000"}
	open := func(opts logs.OpenOptions) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			rc, _, err := h.Open(ctx, allowContainer, opts)
			if err == nil {
				err = rc.Close()
			}
			return err
		}
	}
	events := func(since time.Time, f engine.EventFilter) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			s, err := h.Events(ctx, since, f)
			if err == nil {
				err = s.Close()
			}
			return err
		}
	}
	attach := func(stdin bool) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			out, in, _, err := h.Attach(ctx, allowContainer, stdin)
			if err != nil {
				return err
			}
			if in != nil {
				in.Close() //nolint:errcheck // The stream already ended; the attach determines the result.
			}
			_, err = io.Copy(io.Discard, out)
			out.Close() //nolint:errcheck // The read determines the result.
			return err
		}
	}
	attachStream := func(stdin io.Reader) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			_, _, err := h.AttachStream(ctx, allowContainer, stdin, io.Discard, 1024, func() error { return nil })
			return err
		}
	}
	execStream := func(stdin io.Reader) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			_, _, _, err := h.ExecStream(ctx, allowContainer, []string{"true"}, stdin, io.Discard, 1024)
			return err
		}
	}
	session := func(tty bool) func(context.Context, engine.Host) error {
		return func(ctx context.Context, h engine.Host) error {
			s, _, err := h.StartExecSession(ctx, allowContainer, []string{"sh"}, tty)
			if err == nil {
				err = s.Close()
			}
			return err
		}
	}
	rows := []allowRow{
		{method: "Info", call: func(ctx context.Context, h engine.Host) error { _, err := h.Info(ctx); return err }},
		{method: "Version", call: func(ctx context.Context, h engine.Host) error { _, err := h.Version(ctx); return err }},
		{method: "DiskUsage", call: func(ctx context.Context, h engine.Host) error { _, err := h.DiskUsage(ctx); return err }},
		{method: "NodeID", call: func(ctx context.Context, h engine.Host) error { _, err := h.NodeID(ctx); return err }},
		{method: "LoggingDriver", call: func(ctx context.Context, h engine.Host) error { _, err := h.LoggingDriver(ctx); return err }},
		{method: "PublishedPorts", call: func(ctx context.Context, h engine.Host) error { _, err := h.PublishedPorts(ctx); return err }},
		{method: "Events", name: "a live feed", call: events(time.Time{}, engine.EventFilter{})},
		{method: "Events", name: "since", call: events(since, engine.EventFilter{})},
		{method: "Events", name: "types", call: events(time.Time{}, engine.EventFilter{Types: []string{"container"}})},
		{method: "Events", name: "actions", call: events(time.Time{}, engine.EventFilter{Actions: []string{"die", "oom"}})},
		{method: "Events", name: "since and filters", call: events(since, engine.EventFilter{Types: []string{"container"}, Actions: []string{"die"}})},
		{method: "ReplicaInventory", call: func(ctx context.Context, h engine.Host) error { _, err := h.ReplicaInventory(ctx); return err }},
		{method: "FillReplicaDetails", call: func(ctx context.Context, h engine.Host) error {
			// A replica's container ID is the full ID its inventory listed, and a remote inspect must name it.
			return h.FillReplicaDetails(ctx, []*api.Replica{{ContainerID: allowFullID}})
		}},
		{method: "Containers", call: func(ctx context.Context, h engine.Host) error { _, err := h.Containers(ctx); return err }},
		{method: "Stats", call: func(ctx context.Context, h engine.Host) error { _, err := h.Stats(ctx, allowContainer); return err }},
		{method: "InventoryContainers", call: func(ctx context.Context, h engine.Host) error { _, err := h.InventoryContainers(ctx); return err }},
		{method: "ComposeContainers", call: func(ctx context.Context, h engine.Host) error { _, err := h.ComposeContainers(ctx, "shop"); return err }},
		{method: "ComposeContainerImages", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.ComposeContainerImages(ctx, []engine.ComposeContainer{{ID: allowContainer}})
			return err
		}},
		{method: "InspectContainer", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.InspectContainer(ctx, allowContainer)
			return err
		}},
		{method: "InspectContainerHealth", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.InspectContainerHealth(ctx, allowContainer)
			return err
		}},
		{method: "InspectContainerDetail", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.InspectContainerDetail(ctx, allowContainer)
			return err
		}},
		{method: "DiagnoseContainer", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.DiagnoseContainer(ctx, allowContainer)
			return err
		}},
		{method: "ContainerEnv", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.ContainerEnv(ctx, allowContainer)
			return err
		}},
		{method: "LastContainerExitCode", name: "since and until", call: func(ctx context.Context, h engine.Host) error {
			_, _, err := h.LastContainerExitCode(ctx, allowContainer, since, until)
			return err
		}},
		{method: "CreateContainer", name: "without mounts", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.CreateContainer(ctx, "demo-lab-web-1", spec(""))
			return err
		}},
		{method: "CreateContainer", name: "with a volume mount", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.CreateContainer(ctx, "demo-lab-web-1", spec(`{"Type":"volume","Source":"`+allowVolume+`","Target":"/data"}`))
			return err
		}},
		{method: "StartContainer", call: func(ctx context.Context, h engine.Host) error { return h.StartContainer(ctx, allowContainer) }},
		{method: "StopContainer", name: "no grace", call: func(ctx context.Context, h engine.Host) error { return h.StopContainer(ctx, allowContainer, 0) }},
		{method: "StopContainer", name: "a grace", call: func(ctx context.Context, h engine.Host) error { return h.StopContainer(ctx, allowContainer, 10) }},
		{method: "WaitContainer", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.WaitContainer(ctx, allowContainer)
			return err
		}},
		{method: "RemoveContainer", call: func(ctx context.Context, h engine.Host) error { return h.RemoveContainer(ctx, allowContainer) }},
		{method: "Open", name: "the tail", call: open(logs.OpenOptions{Tail: 100})},
		{method: "Open", name: "no tail", call: open(logs.OpenOptions{})},
		{method: "Open", name: "since", call: open(logs.OpenOptions{Tail: 10, Since: since})},
		{method: "Open", name: "follow", call: open(logs.OpenOptions{Tail: 10, Follow: true})},
		{method: "Open", name: "follow since", call: open(logs.OpenOptions{Follow: true, Since: since})},
		{method: "LogTail", name: "a few lines", call: func(ctx context.Context, h engine.Host) error {
			_, _, err := h.LogTail(ctx, allowContainer, 5, 1024)
			return err
		}},
		{method: "LogTail", name: "many lines", call: func(ctx context.Context, h engine.Host) error {
			_, _, err := h.LogTail(ctx, allowContainer, logs.MaxTail, 1<<20)
			return err
		}},
		{method: "ContainerLogs", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.ContainerLogs(ctx, allowContainer)
			return err
		}},
		{method: "Exec", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.Exec(ctx, allowContainer, []string{"true"})
			return err
		}},
		{method: "ExecDiscard", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.ExecDiscard(ctx, allowContainer, []string{"true"})
			return err
		}},
		{method: "ExecStream", name: "without stdin", call: execStream(nil)},
		{method: "ExecStream", name: "with stdin", call: execStream(strings.NewReader("input"))},
		{method: "ExecExitCode", call: func(ctx context.Context, h engine.Host) error { _, err := h.ExecExitCode(ctx, allowExecID); return err }},
		{method: "ExecRunning", call: func(ctx context.Context, h engine.Host) error { _, err := h.ExecRunning(ctx, allowExecID); return err }},
		{method: "Attach", name: "without stdin", call: attach(false)},
		{method: "Attach", name: "with stdin", call: attach(true)},
		{method: "AttachStream", name: "without stdin", call: attachStream(nil)},
		{method: "AttachStream", name: "with stdin", call: attachStream(strings.NewReader("input"))},
		{method: "StartExecSession", name: "without a terminal", call: session(false)},
		{method: "StartExecSession", name: "with a terminal", call: session(true)},
		{method: "AttachSession", call: func(ctx context.Context, h engine.Host) error {
			s, err := h.AttachSession(ctx, allowContainer)
			if err == nil {
				err = s.Close()
			}
			return err
		}},
		{method: "ResizeExec", call: func(ctx context.Context, h engine.Host) error { return h.ResizeExec(ctx, allowExecID, 24, 80) }},
		{method: "ResizeContainer", call: func(ctx context.Context, h engine.Host) error { return h.ResizeContainer(ctx, allowContainer, 24, 80) }},
		{method: "InventoryImages", call: func(ctx context.Context, h engine.Host) error { _, err := h.InventoryImages(ctx); return err }},
		{method: "ImportImage", name: "without changes", call: func(ctx context.Context, h engine.Host) error {
			return h.ImportImage(ctx, "kedgr-import", "v1", nil, []byte("archive"))
		}},
		{method: "ImportImage", name: "with changes", call: func(ctx context.Context, h engine.Host) error {
			return h.ImportImage(ctx, "127.0.0.1:5000/shop/web", "v1", []string{"CMD [\"sh\"]", "USER 1000"}, []byte("archive"))
		}},
		{method: "CreateVolume", call: func(ctx context.Context, h engine.Host) error {
			return h.CreateVolume(ctx, allowMissingVolume, allowLabels)
		}},
		{method: "RemoveVolume", call: func(ctx context.Context, h engine.Host) error { return h.RemoveVolume(ctx, allowVolume) }},
		{method: "InspectVolume", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.InspectVolume(ctx, allowVolume)
			return err
		}},
		{method: "VolumeExists", name: "present", call: func(ctx context.Context, h engine.Host) error { _, err := h.VolumeExists(ctx, allowVolume); return err }},
		{method: "VolumeExists", name: "absent", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.VolumeExists(ctx, allowMissingVolume)
			return err
		}},
		{method: "VolumeLabels", call: func(ctx context.Context, h engine.Host) error {
			_, _, err := h.VolumeLabels(ctx, allowVolume)
			return err
		}},
		{method: "ProjectVolumes", call: func(ctx context.Context, h engine.Host) error { _, err := h.ProjectVolumes(ctx, "shop"); return err }},
		{method: "ProjectNetworks", call: func(ctx context.Context, h engine.Host) error { _, err := h.ProjectNetworks(ctx, "shop"); return err }},
		{method: "LocalNetwork", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.LocalNetwork(ctx, "shop_default")
			return err
		}},
	}
	for _, form := range slices.Sorted(maps.Keys(images)) {
		ref := images[form]
		rows = append(rows,
			allowRow{method: "ResolveImage", name: form, call: func(ctx context.Context, h engine.Host) error { _, err := h.ResolveImage(ctx, ref, nil); return err }},
			allowRow{method: "PullImage", name: form, call: func(ctx context.Context, h engine.Host) error { return h.PullImage(ctx, ref, nil) }},
			allowRow{method: "InspectImage", name: form, call: func(ctx context.Context, h engine.Host) error { _, err := h.InspectImage(ctx, ref); return err }},
			allowRow{method: "InspectImageContent", name: form + ", API 1.47", call: func(ctx context.Context, h engine.Host) error {
				_, err := h.InspectImageContent(ctx, ref)
				return err
			}},
			allowRow{method: "InspectImageContent", name: form + ", API 1.48", apiVersion: "1.48", call: func(ctx context.Context, h engine.Host) error {
				_, err := h.InspectImageContent(ctx, ref)
				return err
			}},
			allowRow{method: "RemoveUnusedImage", name: form, call: func(ctx context.Context, h engine.Host) error { return h.RemoveUnusedImage(ctx, ref) }},
		)
	}
	rows = append(rows,
		allowRow{method: "ResolveImage", name: "with registry auth", call: func(ctx context.Context, h engine.Host) error {
			_, err := h.ResolveImage(ctx, images["with a registry and port"], auth)
			return err
		}},
		allowRow{method: "PullImage", name: "with registry auth", call: func(ctx context.Context, h engine.Host) error {
			return h.PullImage(ctx, images["with a registry and port"], auth)
		}},
		allowRow{method: "RemoveImageRef", name: "by digest", call: func(ctx context.Context, h engine.Host) error { return h.RemoveImageRef(ctx, images["by digest"]) }},
		allowRow{method: "RemoveImageRef", name: "with a registry and port", call: func(ctx context.Context, h engine.Host) error {
			return h.RemoveImageRef(ctx, "127.0.0.1:5000/shop/web@"+allowDigest)
		}},
	)
	return rows
}

// routeKey names a route by method, version and path, which is what tells two routes apart (nodeproto.NewAllowlist).
func routeKey(r nodeproto.Route) string {
	return r.Method + " " + r.Version + " /" + strings.Join(r.Path, "/")
}

// The node serves the Host interface and nothing else: every request a Host method sends, with every option that changes
// it, is a route of nodeproto.Routes, and every route is sent by some Host method. The table drives every Host method.
func TestNodeAllowsExactlyWhatTheHostSends(t *testing.T) {
	checkHostSendsExactlyTheRoutes(t, allowRows())
}

func checkHostSendsExactlyTheRoutes(t *testing.T, rows []allowRow) {
	docker := &allowDocker{}
	rec, h := newRecordingNode(t, docker, nodeproto.Routes)
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	recorded := map[string]bool{}
	called := map[string]bool{}
	for _, row := range rows {
		called[row.method] = true
		docker.setAPIVersion(cmp.Or(row.apiVersion, "1.47"))
		err := row.call(ctx, h)
		sent := rec.take()
		name := strings.TrimSuffix(row.method+" "+row.name, " ")
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(sent) == 0 {
			t.Errorf("%s sent no request", name)
		}
		for _, s := range sent {
			route, _, ok := allow.Match(s.method, s.path, s.query, s.upgrade)
			if !ok {
				t.Errorf("%s sent %s, which no route allows", name, s)
				continue
			}
			recorded[routeKey(route)] = true
		}
	}
	var unsent []string
	for _, r := range nodeproto.Routes {
		if !recorded[routeKey(r)] {
			unsent = append(unsent, routeKey(r))
		}
	}
	if len(unsent) > 0 {
		t.Errorf("no Host method sent these routes: %s", strings.Join(unsent, "; "))
	}
	var missing []string
	for name := range hostMethods {
		// RunCompose sends no Docker request: the node runs Compose itself at nodeproto.ComposePath, which
		// TestRemoteComposeShipsTheProject and the node's Compose tests cover.
		if !called[name] && name != "RunCompose" {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	for name := range called {
		if !hostMethods[name] {
			t.Errorf("the table calls %s, which is not a Host method", name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("the table drives no row of these Host methods: %s", strings.Join(missing, ", "))
	}
}
