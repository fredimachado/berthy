package node

import (
	"bytes"
	"net/http"
	"testing"

	"kedgr/internal/nodeproto"
)

// TestNodeRefusesFormBodies checks that a forwarded request whose body Docker would read as a form answers 403 route
// before it reaches Docker: Go's ParseForm, which Docker's handlers call, puts a form body's values before the query's,
// so they would replace the parameters Match checked. The engine's own requests carry application/json and still pass.
func TestNodeRefusesFormBodies(t *testing.T) {
	docker := newFakeDocker(t)
	h := newTestHandler(t, docker.dial, fakeHost{})
	const importTarget = "/v1.44/images/create?fromSrc=-&repo=app&tag=v1"
	for _, c := range []struct {
		target string
		types  []string
		body   string
	}{
		{importTarget, []string{"application/x-www-form-urlencoded"}, "fromSrc=http://x"},
		{importTarget, []string{"Application/X-WWW-Form-Urlencoded; charset=utf-8"}, "fromSrc=http://x"},
		{importTarget, []string{"application/x-www-form-urlencoded; =x"}, "fromSrc=http://x"},
		{importTarget, []string{"multipart/form-data; boundary=b"}, "--b\r\nContent-Disposition: form-data; name=\"fromSrc\"\r\n\r\nhttp://x\r\n--b--\r\n"},
		{importTarget, []string{"application/json", "application/x-www-form-urlencoded"}, "fromSrc=http://x"},
		{importTarget, []string{""}, "fromSrc=http://x"},
		{"/v1.44/images/create?fromImage=app:v1", []string{"application/x-www-form-urlencoded"}, "fromImage=other:latest"},
		{"/v1.44/containers/web/stop?t=10", []string{"application/x-www-form-urlencoded"}, "t=0"},
	} {
		header := authorized()
		header["Content-Type"] = c.types
		w := serveBody(h, "POST", c.target, header, []byte(c.body))
		if w.Code != http.StatusForbidden || fault(t, w) != nodeproto.FaultRoute {
			t.Errorf("%s %q: %d %s", c.target, c.types, w.Code, w.Body)
		}
	}
	if got := docker.requests(); len(got) != 0 {
		t.Fatalf("Docker received %+v", got)
	}

	// engine.ImportImage sends its archive with the Content-Type every engine request with a body carries.
	archive := []byte("a tar archive\x00")
	header := authorized()
	header.Set("Content-Type", "application/json")
	if w := serveBody(h, "POST", importTarget, header, archive); w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	got := docker.requests()
	if len(got) != 1 || got[0].URI != importTarget || !bytes.Equal(got[0].Body, archive) {
		t.Fatalf("Docker received %+v", got)
	}
}
