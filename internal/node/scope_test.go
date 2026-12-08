package node

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kedgr/internal/nodeproto"
	"kedgr/internal/scope"
)

// composeLabel is the label Compose puts on every object of a project.
const composeLabel = "com.docker.compose.project"

var (
	kedgrLabels   = map[string]string{scope.LabelProject: "shop", scope.LabelEnvironment: "prod"}
	idWeb         = strings.Repeat("a1", 32)
	idForeign     = strings.Repeat("b2", 32)
	idCompose     = strings.Repeat("c3", 32)
	idComposeCaps = strings.Repeat("c4", 32)
	idComposeFile = strings.Repeat("c5", 32)
	idExecWeb     = strings.Repeat("d4", 32)
	idExecForeign = strings.Repeat("e5", 32)
	idExecGone    = strings.Repeat("f6", 32)
)

// scopedDocker is a fake Docker holding Kedgr's objects, foreign ones and Compose-labelled ones.
func scopedDocker(t *testing.T) *fakeDocker {
	t.Helper()
	d := newFakeDocker(t)
	d.addContainer(idWeb, kedgrLabels, "web.1.abc", idWeb[:12])
	d.addContainer(idForeign, nil, "foreign")
	d.addContainer(idCompose, map[string]string{composeLabel: "shop"}, "compose-web-1")
	d.addContainer(idComposeCaps, map[string]string{composeLabel: "Shop"}, "compose-caps")
	d.addContainer(idComposeFile, map[string]string{composeLabel: "filed"}, "compose-file")
	d.addExec(idExecWeb, idWeb, idExecWeb[:12])
	d.addExec(idExecForeign, idForeign)
	d.addExec(idExecGone, strings.Repeat("0f", 32))
	d.addVolume("data", kedgrLabels)
	d.addVolume("plain", nil)
	d.addVolume("compose_data", map[string]string{composeLabel: "shop"})
	d.addBroken("broken")
	return d
}

// uris answers the method and request URI of each request Docker received.
func uris(got []recorded) []string {
	out := make([]string, 0, len(got))
	for _, r := range got {
		out = append(out, r.Method+" "+r.URI)
	}
	return out
}

// expect serves one authorized request and checks its status, its fault when it is a refusal, and every request Docker
// received for it.
func expect(t *testing.T, h http.Handler, d *fakeDocker, method, target string, body []byte, status int, f nodeproto.Fault, docker ...string) *httptest.ResponseRecorder {
	t.Helper()
	d.reset()
	w := serveBody(h, method, target, authorized(), body)
	if w.Code != status {
		t.Errorf("%s %s: %d %s, want %d", method, target, w.Code, w.Body, status)
	} else if f != "" && fault(t, w) != f {
		t.Errorf("%s %s: fault %s, want %s", method, target, w.Body, f)
	}
	if got := uris(d.requests()); !reflect.DeepEqual(got, docker) && !(len(got) == 0 && len(docker) == 0) {
		t.Errorf("%s %s: Docker received %q, want %q", method, target, got, docker)
	}
	return w
}

func TestNodeRefusesForeignContainers(t *testing.T) {
	d := scopedDocker(t)
	root := t.TempDir()
	h := newTestHandlerAt(t, d.dial, fakeHost{}, root)
	const forbidden = http.StatusForbidden

	// Not Kedgr's: answered 403 scope after the inspects, and never forwarded.
	inspectForeign := "GET /v1.44/containers/foreign/json"
	expect(t, h, d, "GET", "/v1.44/containers/foreign/json", nil, forbidden, nodeproto.FaultScope, inspectForeign)
	expect(t, h, d, "POST", "/v1.44/containers/foreign/stop?t=10", nil, forbidden, nodeproto.FaultScope, inspectForeign)
	expect(t, h, d, "DELETE", "/v1.44/containers/foreign?force=1", nil, forbidden, nodeproto.FaultScope, inspectForeign)
	expect(t, h, d, "POST", "/v1.44/containers/foreign/exec", []byte(`{"Cmd":["sh"]}`), forbidden, nodeproto.FaultScope, inspectForeign)
	expect(t, h, d, "POST", "/v1.44/exec/"+idExecForeign+"/start", []byte(`{}`), forbidden, nodeproto.FaultScope,
		"GET /v1.44/exec/"+idExecForeign+"/json", "GET /v1.44/containers/"+idForeign+"/json")
	expect(t, h, d, "GET", "/v1.44/exec/"+idExecForeign+"/json", nil, forbidden, nodeproto.FaultScope,
		"GET /v1.44/exec/"+idExecForeign+"/json", "GET /v1.44/containers/"+idForeign+"/json")
	expect(t, h, d, "GET", "/v1.44/volumes/plain", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/volumes/plain")
	expect(t, h, d, "DELETE", "/v1.44/volumes/plain", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/volumes/plain")
	// Docker failing the inspect cannot show the object is Kedgr's.
	expect(t, h, d, "POST", "/v1.44/containers/broken/stop", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/containers/broken/json")

	// Kedgr's by its labels: forwarded after the inspects.
	expect(t, h, d, "POST", "/v1.44/containers/web.1.abc/stop?t=10", nil, http.StatusOK, "",
		"GET /v1.44/containers/web.1.abc/json", "POST /v1.44/containers/"+idWeb+"/stop?t=10")
	expect(t, h, d, "POST", "/v1.44/exec/"+idExecWeb+"/start", []byte(`{}`), http.StatusOK, "",
		"GET /v1.44/exec/"+idExecWeb+"/json", "GET /v1.44/containers/"+idWeb+"/json", "POST /v1.44/exec/"+idExecWeb+"/start")
	expect(t, h, d, "DELETE", "/v1.44/volumes/data", nil, http.StatusOK, "", "GET /v1.44/volumes/data", "DELETE /v1.44/volumes/data")

	// A Compose-labelled object is Kedgr's only while its project's directory exists under the Compose root.
	stopCompose := "/v1.44/containers/compose-web-1/stop"
	inspectCompose := "GET /v1.44/containers/compose-web-1/json"
	expect(t, h, d, "POST", stopCompose, nil, forbidden, nodeproto.FaultScope, inspectCompose)
	expect(t, h, d, "GET", "/v1.44/volumes/compose_data", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/volumes/compose_data")
	if err := os.Mkdir(filepath.Join(root, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "filed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, h, d, "POST", stopCompose, nil, http.StatusOK, "", inspectCompose, "POST /v1.44/containers/"+idCompose+"/stop")
	expect(t, h, d, "GET", "/v1.44/volumes/compose_data", nil, http.StatusOK, "", "GET /v1.44/volumes/compose_data", "GET /v1.44/volumes/compose_data")
	// A project name Compose would refuse, even one that names the directory on a file system that ignores case, and a
	// project whose path is a file, are not Kedgr's.
	expect(t, h, d, "POST", "/v1.44/containers/compose-caps/stop", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/containers/compose-caps/json")
	expect(t, h, d, "POST", "/v1.44/containers/compose-file/stop", nil, forbidden, nodeproto.FaultScope, "GET /v1.44/containers/compose-file/json")
	if err := os.Remove(filepath.Join(root, "shop")); err != nil {
		t.Fatal(err)
	}
	expect(t, h, d, "POST", stopCompose, nil, forbidden, nodeproto.FaultScope, inspectCompose)

	// Docker's 404 reaches the caller as Docker answered it, so VolumeExists and the inspects see what they would see
	// in-process.
	w := expect(t, h, d, "GET", "/v1.44/containers/absent/json", nil, http.StatusNotFound, "", "GET /v1.44/containers/absent/json")
	if w.Body.String() != `{"message":"No such container: absent"}` {
		t.Errorf("absent container: %s", w.Body)
	}
	w = expect(t, h, d, "GET", "/v1.44/volumes/absent", nil, http.StatusNotFound, "", "GET /v1.44/volumes/absent")
	if w.Body.String() != `{"message":"get absent: no such volume"}` {
		t.Errorf("absent volume: %s", w.Body)
	}
	expect(t, h, d, "POST", "/v1.44/exec/"+idExecGone+"/start", []byte(`{}`), http.StatusNotFound, "",
		"GET /v1.44/exec/"+idExecGone+"/json", "GET /v1.44/containers/"+strings.Repeat("0f", 32)+"/json")
}

func TestNodeForwardsTheCheckedID(t *testing.T) {
	d := scopedDocker(t)
	h := newTestHandler(t, d.dial, fakeHost{})
	expect(t, h, d, "POST", "/v1.44/containers/web.1.abc/stop?t=10", nil, http.StatusOK, "",
		"GET /v1.44/containers/web.1.abc/json", "POST /v1.44/containers/"+idWeb+"/stop?t=10")
	expect(t, h, d, "GET", "/v1.44/containers/"+idWeb[:12]+"/logs?stdout=1&tail=10", nil, http.StatusOK, "",
		"GET /v1.44/containers/"+idWeb[:12]+"/json", "GET /v1.44/containers/"+idWeb+"/logs?stdout=1&tail=10")
	expect(t, h, d, "POST", "/v1.44/exec/"+idExecWeb[:12]+"/resize?h=40&w=120", nil, http.StatusOK, "",
		"GET /v1.44/exec/"+idExecWeb[:12]+"/json", "GET /v1.44/containers/"+idWeb+"/json", "POST /v1.44/exec/"+idExecWeb+"/resize?h=40&w=120")
}
