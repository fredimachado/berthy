package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/backup"
	"kedgr/internal/engine"
	"kedgr/internal/scope"
	"kedgr/internal/state"
)

// handoffDocker is the Docker of a move's transfers: the volumes it holds, each with its labels and the bytes its archive
// helper prints, and the archive and restore helpers. It records the log driver of each helper it creates.
type handoffDocker struct {
	mu         sync.Mutex
	volumes    map[string]*fakeVolume
	helpers    map[string]handoffHelper
	logDrivers []string
	n          int
	// cutAfter, when above zero, ends each archive stream with an error after that many bytes.
	cutAfter int
	// removeDelay is how long a volume removal takes.
	removeDelay time.Duration
	// failStart makes Docker reject the start of each helper.
	failStart bool
	// stall makes each archive helper write nothing until its attach's context ends.
	stall bool
}

type fakeVolume struct {
	labels  map[string]string
	payload string
	// created and driver are what an inspect shows; a volume put or created here has the fixture's creation time and the
	// local driver.
	created, driver string
}

type handoffHelper struct {
	volume  string
	restore bool
}

func newHandoffDocker() *handoffDocker {
	return &handoffDocker{volumes: map[string]*fakeVolume{}, helpers: map[string]handoffHelper{}}
}

func (d *handoffDocker) put(name, payload string, labels map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.volumes[name] = &fakeVolume{labels: maps.Clone(labels), payload: payload, created: movedCreated, driver: "local"}
}

// replace swaps the volume Docker holds under name for another of the same name, changed by change.
func (d *handoffDocker) replace(name string, change func(*fakeVolume)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v := *d.volumes[name]
	v.labels = maps.Clone(v.labels)
	change(&v)
	d.volumes[name] = &v
}

func (d *handoffDocker) volume(name string) (fakeVolume, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.volumes[name]
	if !ok {
		return fakeVolume{}, false
	}
	return fakeVolume{labels: maps.Clone(v.labels), payload: v.payload, created: v.created, driver: v.driver}, true
}

// helperCount is the number of helpers Docker still holds.
func (d *handoffDocker) helperCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.helpers)
}

func (d *handoffDocker) drivers() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.logDrivers...)
}

func (d *handoffDocker) CreateContainer(_ context.Context, _ string, spec json.RawMessage) (string, error) {
	var s struct {
		Entrypoint []string
		HostConfig struct {
			Mounts    []struct{ Source string }
			LogConfig struct{ Type string }
		}
	}
	if err := json.Unmarshal(spec, &s); err != nil || len(s.HostConfig.Mounts) != 1 || len(s.Entrypoint) != 2 {
		return "", fmt.Errorf("unexpected spec %s", spec)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.n++
	id := fmt.Sprintf("helper-%d", d.n)
	d.helpers[id] = handoffHelper{volume: s.HostConfig.Mounts[0].Source, restore: s.Entrypoint[1] == "volume-extract"}
	d.logDrivers = append(d.logDrivers, s.HostConfig.LogConfig.Type)
	return id, nil
}

// cutReader yields at most left bytes of r, then fails as a cut stream does.
type cutReader struct {
	r    io.Reader
	left int
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, errors.New("the helper's stream was cut")
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= n
	return n, err
}

// volumeWriter fills a volume as the restore helper does.
type volumeWriter struct {
	d    *handoffDocker
	name string
}

func (w volumeWriter) Write(p []byte) (int, error) {
	w.d.mu.Lock()
	defer w.d.mu.Unlock()
	v, ok := w.d.volumes[w.name]
	if !ok {
		return 0, errors.New("no such volume")
	}
	v.payload += string(p)
	return len(p), nil
}

func (volumeWriter) Close() error { return nil }

// stalledStream is a helper's output that brings nothing until its context ends.
type stalledStream struct{ ctx context.Context }

func (s stalledStream) Read([]byte) (int, error) {
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}

func (d *handoffDocker) Attach(ctx context.Context, id string, stdin bool) (io.ReadCloser, io.WriteCloser, *engine.BoundedBuffer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	h, ok := d.helpers[id]
	if !ok {
		return nil, nil, nil, &engine.StatusError{Code: 404}
	}
	if stdin {
		return io.NopCloser(strings.NewReader("")), volumeWriter{d, h.volume}, engine.NewBoundedBuffer(16), nil
	}
	var r io.Reader = strings.NewReader(d.volumes[h.volume].payload)
	if d.stall {
		r = stalledStream{ctx}
	}
	if d.cutAfter > 0 {
		r = &cutReader{r: r, left: d.cutAfter}
	}
	return io.NopCloser(r), nil, engine.NewBoundedBuffer(16), nil
}

func (d *handoffDocker) StartContainer(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failStart {
		return errors.New("helper start rejected")
	}
	return nil
}

func (d *handoffDocker) WaitContainer(context.Context, string) (int, error) { return 0, nil }
func (d *handoffDocker) RemoveContainer(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.helpers, id)
	return nil
}
func (d *handoffDocker) InventoryContainers(context.Context) ([]engine.InventoryContainer, error) {
	return nil, nil
}
func (d *handoffDocker) VolumeExists(_ context.Context, name string) (bool, error) {
	_, ok := d.volume(name)
	return ok, nil
}
func (d *handoffDocker) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.volumes[name]; ok {
		return &engine.StatusError{Code: 409}
	}
	d.volumes[name] = &fakeVolume{labels: maps.Clone(labels), created: movedCreated, driver: "local"}
	return nil
}
func (d *handoffDocker) RemoveVolume(ctx context.Context, name string) error {
	d.mu.Lock()
	delay := d.removeDelay
	d.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.volumes[name]; !ok {
		return &engine.StatusError{Code: 404}
	}
	delete(d.volumes, name)
	return nil
}
func (d *handoffDocker) InspectVolume(_ context.Context, name string) (engine.VolumeInfo, error) {
	v, ok := d.volume(name)
	if !ok {
		return engine.VolumeInfo{}, &engine.StatusError{Code: 404}
	}
	return engine.VolumeInfo{Driver: v.driver, Labels: v.labels, CreatedAt: v.created}, nil
}

// transferEngine is the controller's Docker in a transfer test: the plan fake, with the volume reads of handoffDocker.
type transferEngine struct {
	planEngine
	docker *handoffDocker
}

func (e transferEngine) InspectVolume(ctx context.Context, name string) (engine.VolumeInfo, error) {
	return e.docker.InspectVolume(ctx, name)
}

func (e transferEngine) RemoveVolume(ctx context.Context, name string) error {
	return e.docker.RemoveVolume(ctx, name)
}

// The helper's containers and new volumes are the fake's too, so the move's Archiver on this Host runs there.
func (e transferEngine) CreateContainer(ctx context.Context, name string, spec json.RawMessage) (string, error) {
	return e.docker.CreateContainer(ctx, name, spec)
}

func (e transferEngine) Attach(ctx context.Context, id string, stdin bool) (io.ReadCloser, io.WriteCloser, *engine.BoundedBuffer, error) {
	return e.docker.Attach(ctx, id, stdin)
}

func (e transferEngine) StartContainer(ctx context.Context, id string) error {
	return e.docker.StartContainer(ctx, id)
}

func (e transferEngine) WaitContainer(ctx context.Context, id string) (int, error) {
	return e.docker.WaitContainer(ctx, id)
}

func (e transferEngine) RemoveContainer(ctx context.Context, id string) error {
	return e.docker.RemoveContainer(ctx, id)
}

func (e transferEngine) InventoryContainers(ctx context.Context) ([]engine.InventoryContainer, error) {
	return e.docker.InventoryContainers(ctx)
}

func (e transferEngine) VolumeExists(ctx context.Context, name string) (bool, error) {
	return e.docker.VolumeExists(ctx, name)
}

func (e transferEngine) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	return e.docker.CreateVolume(ctx, name, labels)
}

// The volume every transfer fixture records for its move.
const (
	movedVolume  = "demo-lab_data"
	movedPayload = "the archive of demo-lab_data"
	movedCreated = "2026-12-01T10:00:00Z"
)

// movedLabels say the environment made the volume, so it moves without a recorded app (amendment A9-1).
var movedLabels = map[string]string{"com.docker.compose.project": "demo-lab-api", scope.LabelProject: "demo", scope.LabelEnvironment: "lab"}

// transferFixture is an environment parked for a move on one side, served over HTTP, with a Docker that holds its volume
// (the source) or does not yet (the target).
type transferFixture struct {
	*approvalFixture
	docker  *handoffDocker
	attempt string
	srv     *httptest.Server
	// inflight counts the server's handlers: one that took its connection over is not tracked by the server.
	inflight sync.WaitGroup
}

func newTransferFixture(t *testing.T, side state.HandoffSide) *transferFixture {
	t.Helper()
	ctx := t.Context()
	f := &transferFixture{approvalFixture: newApprovalFixture(t, false, nil), docker: newHandoffDocker()}
	f.ctrl.StateDir = f.dir
	f.ctrl.Engine = transferEngine{docker: f.docker}
	f.ctrl.Hosts = hostOf(f.ctrl.Engine)
	h, err := f.s.BeginPark(ctx, state.Actor{ID: "admin"}, "10.0.0.1:7443", "10.0.0.2:7443", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.FinishPark(ctx, h.Attempt, []state.HandoffVolume{{Name: movedVolume, Labels: movedLabels, Created: movedCreated}}); err != nil {
		t.Fatal(err)
	}
	f.attempt = h.Attempt
	if side == state.HandoffTarget {
		h.Phase, h.Side = state.HandoffParked, state.HandoffTarget
		if err = f.s.SetHandoffForTest(ctx, h); err != nil {
			t.Fatal(err)
		}
	} else {
		f.docker.put(movedVolume, movedPayload, movedLabels)
	}
	f.h = f.handler(nil)
	// The server serves whatever f.h holds when a request comes, so a test can swap the handler, never the server.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.inflight.Add(1)
		defer f.inflight.Done()
		f.h.ServeHTTP(w, r)
	}))
	f.srv = srv
	// A handler that writes the store returns before the store closes.
	t.Cleanup(func() {
		srv.Close()
		f.inflight.Wait()
	})
	return f
}

// handler is the environment's handler with backups, whose transfers are set's, or its own when set is nil.
func (f *transferFixture) handler(set *transferSet) http.Handler {
	arch := &backup.Archiver{Engine: f.docker, Image: func(context.Context) (string, error) { return "kedgr-helper:test", nil }, Project: "demo", Env: "lab"}
	return newDeploymentHandler(f.cfg, nil, nil, f.ctrl, nil, nil, newBackups("lab", f.ctrl, arch, nil, nil), newLimits(), nil, set, nil)
}

// get requests path of the environment over HTTP with the admin token.
func (f *transferFixture) get(path string) *http.Response {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), "GET", f.srv.URL+"/v1/projects/demo/environments/lab"+path, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+apAdminToken)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (f *transferFixture) exports() []state.HandoffExport {
	f.t.Helper()
	got, err := f.s.HandoffExportsForTest(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// wantRefusal reads a JSON refusal with its status and message.
func wantRefusal(t *testing.T, name string, resp *http.Response, status int, message string) {
	t.Helper()
	var got struct{ Code, Message string }
	body, err := io.ReadAll(resp.Body)
	if err != nil || json.Unmarshal(body, &got) != nil || resp.StatusCode != status || got.Message != message ||
		resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s = %d %s %q (%v), want %d %q as JSON", name, resp.StatusCode, resp.Header.Get("Content-Type"), body, err, status, message)
	}
}

// A parked source streams a snapshot of its state, taken beside it, with the ID of the key that seals it and its SHA-256.
// The copy is recorded as an export of the move before a byte goes out, and the snapshot is removed after.
func TestHandoffStateStreamsSnapshot(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	resp := f.get("/handoff/state")
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET handoff/state = %d, %v", resp.StatusCode, err)
	}
	sum := sha256Hex(body)
	if resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("Kedgr-Key-Id") != f.s.KeyID() ||
		resp.Header.Get("Kedgr-Sha256") != sum || resp.ContentLength != int64(len(body)) {
		t.Fatalf("headers %v, length %d, want the key %s and the SHA-256 %s of %d bytes", resp.Header, resp.ContentLength, f.s.KeyID(), sum, len(body))
	}
	if !bytes.HasPrefix(body, []byte("SQLite format 3")) {
		t.Fatalf("body starts %q, want a SQLite database", body[:min(len(body), 16)])
	}
	if got, want := f.exports(), []state.HandoffExport{{Kind: "state", SHA256: sum, Size: int64(len(body))}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("exports %+v, want %+v", got, want)
	}
	// The handler removes its snapshot as it returns, after the last byte: closing the server waits for it.
	f.srv.Close()
	if left, err := filepath.Glob(filepath.Join(f.dir, "snapshot-*")); err != nil || len(left) != 0 {
		t.Fatalf("snapshots left %v (%v), want none", left, err)
	}

	// Only a parked source exports its state.
	target := newTransferFixture(t, state.HandoffTarget)
	wantRefusal(t, "GET handoff/state on a target", target.get("/handoff/state"), http.StatusConflict, notParkedSource)
	if got := target.exports(); len(got) != 0 {
		t.Fatalf("exports on the target %+v, want none", got)
	}
}

// A complete archive is recorded as an export of the move with the SHA-256 and size of what was streamed. A cut one records
// nothing: only a copy the source streamed whole can later prove what the target holds.
func TestExportsRecorded(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	resp := f.get("/handoff/volumes/" + movedVolume + "/archive")
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != movedPayload {
		t.Fatalf("archive = %d %q, %v, want the volume's archive", resp.StatusCode, body, err)
	}
	want := []state.HandoffExport{{Kind: "volume", Name: movedVolume, SHA256: sha256Hex(body), Size: int64(len(body))}}
	if got := f.exports(); !reflect.DeepEqual(got, want) {
		t.Fatalf("exports %+v, want %+v", got, want)
	}

	cut := newTransferFixture(t, state.HandoffSource)
	cut.docker.cutAfter = 5
	resp = cut.get("/handoff/volumes/" + movedVolume + "/archive")
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a cut archive read to its end, want an error")
	}
	if got := cut.exports(); len(got) != 0 {
		t.Fatalf("exports after a cut archive %+v, want none", got)
	}
}

// An archive that fails once bytes went out cuts the response, so the client sees a stream cut inside its body, never a
// complete one. One that fails before any byte answers with a fixed refusal. The helpers keep no log of the volume's data.
func TestHandoffArchiveCutsTheStreamOnFailure(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	f.docker.cutAfter = 5
	resp := f.get("/handoff/volumes/" + movedVolume + "/archive")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("cut archive = %d %s, want the stream started", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	body, err := io.ReadAll(resp.Body)
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(body) != movedPayload[:5] {
		t.Fatalf("cut archive read %q, %v, want its first bytes and io.ErrUnexpectedEOF", body, err)
	}
	if drivers := f.docker.drivers(); len(drivers) == 0 || slices.ContainsFunc(drivers, func(d string) bool { return d != "none" }) {
		t.Fatalf("helper log drivers %v, want none for each", drivers)
	}

	// Docker no longer holds the volume: the archive fails before a byte, with the fixed refusal.
	gone := newTransferFixture(t, state.HandoffSource)
	if err := gone.docker.RemoveVolume(t.Context(), movedVolume); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "archive of a missing volume", gone.get("/handoff/volumes/"+movedVolume+"/archive"), http.StatusServiceUnavailable, archiveFailed)
	wantRefusal(t, "archive of an unlisted volume", gone.get("/handoff/volumes/demo-lab_other/archive"), http.StatusNotFound, volumeNotListed)
	target := newTransferFixture(t, state.HandoffTarget)
	wantRefusal(t, "archive on a target", target.get("/handoff/volumes/"+movedVolume+"/archive"), http.StatusConflict, notParkedSource)
	for _, fx := range []*transferFixture{f, gone, target} {
		if got := fx.exports(); len(got) != 0 {
			t.Fatalf("exports %+v, want none", got)
		}
	}

	// An agent without backups has no archiver.
	none := newTransferFixture(t, state.HandoffSource)
	none.h = NewDeploymentHandlerWithBackups(none.cfg, nil, nil, none.ctrl, nil, nil, nil)
	wantRefusal(t, "archive without backups", none.get("/handoff/volumes/"+movedVolume+"/archive"), http.StatusServiceUnavailable, archivesDisabled)
}

// A volume replaced under the recorded name after the park is not the copy the move recorded: an operator's volume of the
// same name would otherwise be streamed and its checksum recorded as a valid export. The archive is refused before a
// helper starts, with a fixed text, and nothing is recorded. The creation time and the labels are the volume's identity
// (the replacement with another label still carries the environment's labels, so only the identity tells it apart), and
// the volume must still be one that moves with the environment.
func TestHandoffArchiveRefusesAReplacedVolume(t *testing.T) {
	for name, change := range map[string]func(*fakeVolume){
		"created": func(v *fakeVolume) { v.created = "2026-12-02T09:00:00Z"; v.payload = "the operator's data" },
		"labels":  func(v *fakeVolume) { v.labels["made-by"] = "operator" },
		"driver":  func(v *fakeVolume) { v.driver = "nfs" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newTransferFixture(t, state.HandoffSource)
			f.docker.replace(movedVolume, change)
			// A retry keeps the parked volume record and meets the same refusal, so the text names the two ways out.
			wantRefusal(t, "archive of a replaced volume", f.get("/handoff/volumes/"+movedVolume+"/archive"), http.StatusConflict,
				"the volume is not the one the move recorded: put the original volume back, or run kedgr migrate --abort")
			if got := f.exports(); len(got) != 0 {
				t.Fatalf("exports %+v, want none", got)
			}
			if drivers := f.docker.drivers(); len(drivers) != 0 {
				t.Fatalf("helpers %v, want none started", drivers)
			}
		})
	}
}

// pipeWriter is a response writer whose body goes to a pipe, as a server's goes to its connection: a write blocks until the
// client reads it, and the connection's write deadline fails it. It keeps the last deadline set.
type pipeWriter struct {
	header   http.Header
	conn     net.Conn
	mu       sync.Mutex
	deadline time.Time
}

func (w *pipeWriter) Header() http.Header         { return w.header }
func (w *pipeWriter) WriteHeader(int)             {}
func (w *pipeWriter) Write(p []byte) (int, error) { return w.conn.Write(p) }
func (w *pipeWriter) FlushError() error           { return nil }
func (w *pipeWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = d
	return w.conn.SetWriteDeadline(d)
}

func (w *pipeWriter) lastDeadline() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.deadline
}

// pipedArchive starts an archive download of the moved volume through h whose client reads its first read bytes and then
// stops reading, so a handler with more to send blocks in a response write. served receives what the handler panicked with,
// or nil. The pipe is closed and the request's context ended when the bubble's test ends, which releases the handler.
func pipedArchive(t *testing.T, h http.Handler, read int) (served chan any, w *pipeWriter) {
	t.Helper()
	agentEnd, peer := net.Pipe()
	t.Cleanup(func() {
		_ = peer.Close()     //nolint:errcheck // The test is over; closing ends the handler's write too.
		_ = agentEnd.Close() //nolint:errcheck // As above.
	})
	// The client going away ends the request's context, as a server does when the connection closes: with the pipe, it
	// releases a handler still waiting on its helper.
	ctx, gone := context.WithCancel(context.Background())
	t.Cleanup(gone)
	served = make(chan any, 1)
	w = &pipeWriter{header: http.Header{}, conn: agentEnd}
	go func() {
		defer func() { served <- recover() }()
		r := httptest.NewRequestWithContext(ctx, "GET", "/v1/projects/demo/environments/lab/handoff/volumes/"+movedVolume+"/archive", nil)
		r.Header.Set("Authorization", "Bearer "+apAdminToken)
		h.ServeHTTP(w, r)
	}()
	first := make([]byte, read)
	if _, err := io.ReadFull(peer, first); err != nil || string(first) != movedPayload[:read] {
		t.Fatalf("first bytes %q, %v, want %q", first, err, movedPayload[:read])
	}
	synctest.Wait()
	return served, w
}

// An archive download is the runtime's, as an import is (council-b F4): a client that stops reading holds the handler in a
// response write, and a helper yet to write holds it in the archive, with the store in use either way. Shutdown cuts the
// write and stops the helper at once, and joins the handler before the store closes. A cut archive records no export.
func TestHandoffArchiveEndsAtShutdown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stall bool
		read  int
		ended any // what the handler panics with
	}{
		{name: "a client that stopped reading", read: 5, ended: http.ErrAbortHandler},
		{name: "a helper yet to write", stall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTransferFixture(t, state.HandoffSource)
			f.docker.stall = tc.stall
			synctest.Test(t, func(t *testing.T) {
				set := newTransferSet()
				served, _ := pipedArchive(t, f.handler(set), tc.read)
				start := time.Now()
				set.closeAll()
				set.wait()
				if elapsed := time.Since(start); elapsed != 0 {
					t.Fatalf("shutdown waited %v, want the download ended at once", elapsed)
				}
				// The join is what shutdown waits for before the store closes: by then the helper is gone and nothing was
				// recorded. The handler's goroutine reports its end after it released the transfer, so it is read apart.
				if n := f.docker.helperCount(); n != 0 {
					t.Fatalf("%d helpers left when the transfers were joined, want the archive helper removed", n)
				}
				if got := f.exports(); len(got) != 0 {
					t.Fatalf("exports %+v, want none", got)
				}
				select {
				case p := <-served:
					if p != tc.ended {
						t.Fatalf("handler ended with %v, want %v", p, tc.ended)
					}
				case <-time.After(time.Hour): // A failure-only watchdog, in fake time.
					t.Fatal("the handler did not return after the transfers were joined")
				}
			})
		})
	}
}

// Each write of an archive must reach the client within importIdle, the budget an import's client has for its next frame:
// a client that stops reading fails the write then, and the handler cuts the response and removes its helper.
func TestHandoffArchiveWriteDeadline(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	synctest.Test(t, func(t *testing.T) {
		served, _ := pipedArchive(t, f.h, 5)
		start := time.Now()
		if p := <-served; p != http.ErrAbortHandler {
			t.Fatalf("handler ended with %v, want the response cut", p)
		}
		if elapsed := time.Since(start); elapsed != importIdle {
			t.Fatalf("the stalled write failed after %v, want %v", elapsed, importIdle)
		}
	})
	if got := f.exports(); len(got) != 0 {
		t.Fatalf("exports %+v, want none", got)
	}
	if n := f.docker.helperCount(); n != 0 {
		t.Fatalf("%d helpers left, want the archive helper removed", n)
	}
}

// A complete archive clears the write deadline it set, so a later request on the same connection, such as a long state
// download, does not inherit it.
func TestHandoffArchiveClearsItsWriteDeadline(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	synctest.Test(t, func(t *testing.T) {
		served, w := pipedArchive(t, f.h, len(movedPayload))
		if p := <-served; p != nil {
			t.Fatalf("handler ended with %v, want the archive complete", p)
		}
		if d := w.lastDeadline(); !d.IsZero() {
			t.Fatalf("write deadline left at %v, want it cleared", d)
		}
	})
	if got := f.exports(); len(got) != 1 {
		t.Fatalf("exports %+v, want the complete archive's", got)
	}
}

// The move's archive runs on the Host SoleHost returned: the volume is read there even when the agent's own Archiver, the
// template every server's Archiver copies, has another Docker, which runs no helper (4d review F8).
func TestHandoffArchiveRunsOnTheCheckedHost(t *testing.T) {
	f := newTransferFixture(t, state.HandoffSource)
	elsewhere := newHandoffDocker()
	arch := &backup.Archiver{Engine: elsewhere, Image: func(context.Context) (string, error) { return "kedgr-helper:test", nil }, Project: "demo", Env: "lab"}
	f.h = newDeploymentHandler(f.cfg, nil, nil, f.ctrl, nil, nil, newBackups("lab", f.ctrl, arch, nil, nil), newLimits(), nil, nil, nil)
	resp := f.get("/handoff/volumes/" + movedVolume + "/archive")
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("archive = %d, %d bytes, %v; want the volume's archive", resp.StatusCode, len(body), err)
	}
	if n := len(elsewhere.drivers()); n != 0 {
		t.Fatalf("the template's Docker ran %d helpers", n)
	}
	if n := len(f.docker.drivers()); n == 0 {
		t.Fatal("the checked Host ran no helper")
	}
}
