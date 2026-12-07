package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"kedgr/internal/metrics"
	"kedgr/internal/state"
)

const containerID = "0123456789abcdef0123"

// fakeHost and fakeDocker feed the collector fixed samples, so a test knows exactly what the exporter must send.
type fakeHost struct{ host metrics.Host }

func (f fakeHost) Read(context.Context) metrics.Host { return f.host }

type fakeDocker struct{}

func (fakeDocker) Containers(context.Context) ([]metrics.ContainerRef, error) {
	return []metrics.ContainerRef{{ID: containerID}}, nil
}
func (fakeDocker) Stats(context.Context, string) (metrics.RawContainer, error) {
	return metrics.RawContainer{MemoryUsage: 300, MemoryLimit: 1000, NetworkRXBytes: 10, NetworkTXBytes: 20, BlockReadBytes: 30, BlockWriteBytes: 40}, nil
}

// testHost is a host sample with round numbers, so every expected value is easy to read.
func testHost() metrics.Host {
	cpu := 25.0
	temperature, count, uptime := 48.5, uint64(4), uint64(15599)
	total, available, swapTotal, swapFree := uint64(1000), uint64(400), uint64(500), uint64(500)
	read, written, rx, tx := uint64(4096), uint64(2048), uint64(100), uint64(200)
	return metrics.Host{
		CPUPercent:      &cpu,
		CPUTempCelsius:  &temperature,
		CPUCount:        &count,
		UptimeSeconds:   &uptime,
		MemoryTotal:     &total,
		MemoryAvailable: &available,
		SwapTotal:       &swapTotal,
		SwapFree:        &swapFree,
		Load:            []float64{0.5, 0.6, 0.7},
		DiskReadBytes:   &read,
		DiskWriteBytes:  &written,
		NetworkRXBytes:  &rx,
		NetworkTXBytes:  &tx,
		Mounts: []metrics.Mount{
			{Path: "/", Total: 1000, Available: 250, InodesTotal: 1234, InodesFree: 56},
			{Path: "/byte-only", Total: 2000, Available: 1000},
			{Path: "/full-inodes", Total: 3000, Available: 1500, InodesTotal: 500, InodesFree: 0},
		},
	}
}

func testChecks(context.Context) ([]state.CheckState, error) {
	return []state.CheckState{
		{Name: "disk:/", State: "ok"},
		{Name: "peer:prod", State: "warning"},
		{Name: "probe:web", State: "critical"},
		{Name: "restarts:api-web", State: "unknown"},
	}, nil
}

// testCollector returns a collector fed by testHost and one container, once its first sample exists.
func testCollector(t *testing.T) *metrics.Collector {
	t.Helper()
	col := metrics.New(fakeHost{host: testHost()}, fakeDocker{})
	sampled, unsubscribe := col.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); col.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done; unsubscribe() })
	waitEvent(t, "the first sample", sampled)
	return col
}

// point is one data point of an exported metric.
type point struct {
	attrs map[string]string
	value float64
}

// fromSDK flattens SDK metric data into metric name -> data points.
func fromSDK(rm metricdata.ResourceMetrics) map[string][]point {
	out := map[string][]point{}
	add := func(name string, set attribute.Set, v float64) {
		attrs := map[string]string{}
		for it := set.Iter(); it.Next(); {
			kv := it.Attribute()
			attrs[string(kv.Key)] = kv.Value.String()
		}
		out[name] = append(out[name], point{attrs, v})
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Gauge[int64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, float64(dp.Value))
				}
			case metricdata.Gauge[float64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, dp.Value)
				}
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, float64(dp.Value))
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, dp.Value)
				}
			}
		}
	}
	return out
}

// checkPoint fails the test unless the metric has a data point with exactly these attributes and this value.
func checkPoint(t *testing.T, points map[string][]point, name string, attrs map[string]string, want float64) {
	t.Helper()
	if attrs == nil {
		attrs = map[string]string{}
	}
	for _, p := range points[name] {
		if maps.Equal(p.attrs, attrs) {
			if p.value != want {
				t.Errorf("%s %v = %v, want %v", name, attrs, p.value, want)
			}
			return
		}
	}
	t.Errorf("%s %v: no such data point (have %v)", name, attrs, points[name])
}

func TestObservationsCoverHostContainersAndChecks(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	meter := mp.Meter("test")
	in, observables, err := newInstruments(meter)
	if err != nil {
		t.Fatal(err)
	}
	cpu := 150.0
	containers := []metrics.Container{
		{ID: containerID, CPUPercent: &cpu, MemoryUsage: 300, MemoryLimit: 1000, NetworkRXBytes: 10, NetworkTXBytes: 20, BlockReadBytes: 30, BlockWriteBytes: 40},
		{ID: "fedcba987654ffff", Error: "container is gone"},
	}
	host := testHost()
	e := &Exporter{Checks: testChecks}
	if _, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		observeHost(o, in, host)
		observeContainers(o, in, containers)
		e.observe(ctx, o, in)
		return nil
	}, observables...); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	points := fromSDK(rm)

	checkPoint(t, points, "system.cpu.utilization", nil, 0.25)
	checkPoint(t, points, "hw.temperature", map[string]string{"hw.id": "cpu", "hw.sensor_location": "cpu"}, 48.5)
	checkPoint(t, points, "system.cpu.logical.count", nil, 4)
	checkPoint(t, points, "system.uptime", nil, 15599)
	checkPoint(t, points, "system.memory.usage", map[string]string{"system.memory.state": "used"}, 600)
	checkPoint(t, points, "system.memory.usage", map[string]string{"system.memory.state": "free"}, 400)
	checkPoint(t, points, "system.memory.limit", nil, 1000)
	checkPoint(t, points, "system.paging.usage", map[string]string{"system.paging.state": "used"}, 0)
	checkPoint(t, points, "system.paging.usage", map[string]string{"system.paging.state": "free"}, 500)
	checkPoint(t, points, "system.cpu.load_average.1m", nil, 0.5)
	checkPoint(t, points, "system.cpu.load_average.5m", nil, 0.6)
	checkPoint(t, points, "system.cpu.load_average.15m", nil, 0.7)
	checkPoint(t, points, "system.filesystem.usage", map[string]string{"system.filesystem.mountpoint": "/", "system.filesystem.state": "used"}, 750)
	checkPoint(t, points, "system.filesystem.usage", map[string]string{"system.filesystem.mountpoint": "/", "system.filesystem.state": "free"}, 250)
	checkPoint(t, points, "system.filesystem.usage", map[string]string{"system.filesystem.mountpoint": "/byte-only", "system.filesystem.state": "free"}, 1000)
	checkPoint(t, points, "kedgr.filesystem.inodes.total", map[string]string{"system.filesystem.mountpoint": "/"}, 1234)
	checkPoint(t, points, "kedgr.filesystem.inodes.free", map[string]string{"system.filesystem.mountpoint": "/"}, 56)
	checkPoint(t, points, "kedgr.filesystem.inodes.total", map[string]string{"system.filesystem.mountpoint": "/full-inodes"}, 500)
	checkPoint(t, points, "kedgr.filesystem.inodes.free", map[string]string{"system.filesystem.mountpoint": "/full-inodes"}, 0)
	for _, name := range []string{"kedgr.filesystem.inodes.total", "kedgr.filesystem.inodes.free"} {
		if len(points[name]) != 2 {
			t.Errorf("%s: got %d points, want 2 counted mounts", name, len(points[name]))
		}
	}
	checkPoint(t, points, "system.disk.io", map[string]string{"disk.io.direction": "read"}, 4096)
	checkPoint(t, points, "system.disk.io", map[string]string{"disk.io.direction": "write"}, 2048)
	checkPoint(t, points, "system.network.io", map[string]string{"network.io.direction": "receive"}, 100)
	checkPoint(t, points, "system.network.io", map[string]string{"network.io.direction": "transmit"}, 200)
	checkPoint(t, points, "container.cpu.utilization", map[string]string{"container.id": "0123456789ab"}, 1.5)
	checkPoint(t, points, "container.memory.usage", map[string]string{"container.id": "0123456789ab"}, 300)
	checkPoint(t, points, "container.memory.limit", map[string]string{"container.id": "0123456789ab"}, 1000)
	checkPoint(t, points, "container.network.io", map[string]string{"container.id": "0123456789ab", "network.io.direction": "transmit"}, 20)
	checkPoint(t, points, "container.disk.io", map[string]string{"container.id": "0123456789ab", "disk.io.direction": "write"}, 40)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "disk:/"}, 0)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "peer:prod"}, 1)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "probe:web"}, 2)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "restarts:api-web"}, -1)

	for name, pts := range points {
		for _, p := range pts {
			if p.attrs["container.id"] == "fedcba987654" {
				t.Errorf("%s reported for a container whose sample failed", name)
			}
		}
	}
	counters := map[string]bool{"system.disk.io": true, "system.network.io": true, "container.network.io": true, "container.disk.io": true}
	units := map[string]string{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			units[m.Name] = m.Unit
			if strings.HasPrefix(m.Name, "kedgr.filesystem.inodes.") {
				if _, ok := m.Data.(metricdata.Gauge[int64]); !ok || m.Unit != "{inode}" {
					t.Errorf("%s: data %T unit %q, want int64 gauge with unit {inode}", m.Name, m.Data, m.Unit)
				}
			}
			if _, ok := m.Data.(metricdata.Sum[int64]); ok != counters[m.Name] {
				t.Errorf("%s: counter %v, want %v", m.Name, ok, counters[m.Name])
			}
		}
	}
	for name, want := range map[string]string{"hw.temperature": "Cel", "system.cpu.logical.count": "{cpu}", "system.uptime": "s"} {
		if got := units[name]; got != want {
			t.Errorf("%s: unit %q, want %q", name, got, want)
		}
	}
}

func TestAbsentHostFactsAreNotExported(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	meter := mp.Meter("test")
	in, observables, err := newInstruments(meter)
	if err != nil {
		t.Fatal(err)
	}
	host := testHost()
	if _, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		observeHost(o, in, host)
		return nil
	}, observables...); err != nil {
		t.Fatal(err)
	}
	collect := func() map[string][]point {
		t.Helper()
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &rm); err != nil {
			t.Fatal(err)
		}
		return fromSDK(rm)
	}

	names := []string{"hw.temperature", "system.cpu.logical.count", "system.uptime"}
	present := collect()
	for _, name := range names {
		if got := len(present[name]); got != 1 {
			t.Errorf("%s: got %d data points before clearing the host facts, want 1", name, got)
		}
	}
	host.CPUTempCelsius, host.CPUCount, host.UptimeSeconds = nil, nil, nil
	points := collect()
	for _, name := range names {
		if got := points[name]; len(got) != 0 {
			t.Errorf("%s reported with no host value: %v", name, got)
		}
	}
	checkPoint(t, points, "system.cpu.utilization", nil, 0.25)
}

// receiver is an OTLP/HTTP metrics endpoint. It decodes each accepted request and keeps the headers it arrived with.
type receiver struct {
	srv       *httptest.Server
	delivered chan struct{}

	mu       sync.Mutex
	status   int    // when not zero, every request is answered with this status and is not recorded
	reply    string // the body that goes with status
	requests []received
}

type received struct {
	header  http.Header
	request *colmetricspb.ExportMetricsServiceRequest
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	rc := &receiver{delivered: make(chan struct{}, 1)}
	rc.srv = httptest.NewServer(http.HandlerFunc(rc.serve))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *receiver) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			http.Error(w, "bad gzip", http.StatusBadRequest)
			return
		}
		if body, err = io.ReadAll(zr); err != nil {
			http.Error(w, "bad gzip", http.StatusBadRequest)
			return
		}
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/metrics" {
		http.NotFound(w, r)
		return
	}
	if rc.status != 0 {
		w.WriteHeader(rc.status)
		_, _ = io.WriteString(w, rc.reply)
		return
	}
	var req colmetricspb.ExportMetricsServiceRequest
	if err := proto.Unmarshal(body, &req); err != nil {
		http.Error(w, "not OTLP protobuf", http.StatusBadRequest)
		return
	}
	rc.requests = append(rc.requests, received{header: r.Header.Clone(), request: &req})
	select {
	case rc.delivered <- struct{}{}:
	default:
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (rc *receiver) setStatus(status int, reply string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.status, rc.reply = status, reply
}

func (rc *receiver) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.requests)
}

func (rc *receiver) snapshot() []received {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return slices.Clone(rc.requests)
}

// decodeRequests flattens the metrics of the requests into metric name -> data points. It also returns the resource
// attributes of the first request.
func decodeRequests(reqs []received) (map[string][]point, map[string]string) {
	out := map[string][]point{}
	resource := map[string]string{}
	for i, rq := range reqs {
		for _, rm := range rq.request.GetResourceMetrics() {
			if i == 0 {
				for _, kv := range rm.GetResource().GetAttributes() {
					resource[kv.GetKey()] = kv.GetValue().GetStringValue()
				}
			}
			for _, sm := range rm.GetScopeMetrics() {
				for _, m := range sm.GetMetrics() {
					for _, dp := range numberPoints(m) {
						attrs := map[string]string{}
						for _, kv := range dp.GetAttributes() {
							attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
						}
						v := dp.GetAsDouble()
						if _, isInt := dp.Value.(*metricspb.NumberDataPoint_AsInt); isInt {
							v = float64(dp.GetAsInt())
						}
						out[m.GetName()] = append(out[m.GetName()], point{attrs, v})
					}
				}
			}
		}
	}
	return out, resource
}

// numberPoints returns the data points of a gauge or a sum.
func numberPoints(m *metricspb.Metric) []*metricspb.NumberDataPoint {
	if g := m.GetGauge(); g != nil {
		return g.GetDataPoints()
	}
	return m.GetSum().GetDataPoints()
}

func waitEvent(t *testing.T, what string, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// startExporter runs e in the background. It returns the function that cancels Run, and a channel that closes once Run
// has returned.
func startExporter(t *testing.T, e *Exporter) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		e.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-finished
	})
	return stop, finished
}

// logSink keeps the operational messages an exporter logs.
type logSink struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logSink) add(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, msg)
}

func (l *logSink) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}

func fixedConfig(cfg *Config) func(context.Context) (*Config, error) {
	return func(context.Context) (*Config, error) { return cfg, nil }
}

func TestTheResourceHasTheProject(t *testing.T) {
	rc := newReceiver(t)
	e := &Exporter{Project: "demo", Env: "lab", Collector: testCollector(t), Checks: testChecks}
	p, err := e.start(t.Context(), Config{Endpoint: rc.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.stop(p) })
	if err := e.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, resource := decodeRequests(rc.snapshot())
	if resource["kedgr.project"] != "demo" || resource["deployment.environment.name"] != "lab" {
		t.Fatalf("resource %v", resource)
	}
}

func TestExportDeliversMetricsWithHeaders(t *testing.T) {
	rc := newReceiver(t)
	cfg := &Config{Endpoint: rc.srv.URL, Headers: map[string]string{"authorization": "Bearer TEST-ONLY-1"}}
	e := &Exporter{Env: "lab", Collector: testCollector(t), Checks: testChecks, Config: fixedConfig(cfg), exportEvery: 20 * time.Millisecond, configEvery: time.Hour}
	startExporter(t, e)
	waitEvent(t, "an export", rc.delivered)
	reqs := rc.snapshot()

	h := reqs[0].header
	if got := h.Get("Authorization"); got != "Bearer TEST-ONLY-1" {
		t.Fatal("the authorization header from the secret did not arrive")
	}
	if got := h.Get("Content-Type"); got != "application/x-protobuf" {
		t.Fatalf("content type %q", got)
	}
	points, resource := decodeRequests(reqs)
	for k, want := range map[string]string{"service.name": "kedgr-agent", "deployment.environment.name": "lab"} {
		if resource[k] != want {
			t.Errorf("resource %s = %q, want %q", k, resource[k], want)
		}
	}
	if resource["host.name"] == "" {
		t.Error("resource has no host.name")
	}
	checkPoint(t, points, "system.cpu.utilization", nil, 0.25)
	checkPoint(t, points, "system.memory.usage", map[string]string{"system.memory.state": "used"}, 600)
	checkPoint(t, points, "system.filesystem.usage", map[string]string{"system.filesystem.mountpoint": "/", "system.filesystem.state": "free"}, 250)
	checkPoint(t, points, "kedgr.filesystem.inodes.total", map[string]string{"system.filesystem.mountpoint": "/"}, 1234)
	checkPoint(t, points, "kedgr.filesystem.inodes.free", map[string]string{"system.filesystem.mountpoint": "/"}, 56)
	checkPoint(t, points, "kedgr.filesystem.inodes.total", map[string]string{"system.filesystem.mountpoint": "/full-inodes"}, 500)
	checkPoint(t, points, "kedgr.filesystem.inodes.free", map[string]string{"system.filesystem.mountpoint": "/full-inodes"}, 0)
	checkPoint(t, points, "system.network.io", map[string]string{"network.io.direction": "transmit"}, 200)
	checkPoint(t, points, "container.memory.usage", map[string]string{"container.id": "0123456789ab"}, 300)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "probe:web"}, 2)
	checkPoint(t, points, "kedgr.check.state", map[string]string{"kedgr.check": "restarts:api-web"}, -1)
}

func TestReconfigurationSwitchesEndpointAndStopsWhenOff(t *testing.T) {
	first, second := newReceiver(t), newReceiver(t)
	var mu sync.Mutex
	offReads := make(chan struct{}, 1)
	current := &Config{Endpoint: first.srv.URL, Headers: map[string]string{"x-team": "one"}}
	setConfig := func(c *Config) {
		mu.Lock()
		defer mu.Unlock()
		current = c
	}
	e := &Exporter{Env: "lab", Collector: testCollector(t), Checks: testChecks, exportEvery: 20 * time.Millisecond, configEvery: 20 * time.Millisecond}
	e.Config = func(context.Context) (*Config, error) {
		mu.Lock()
		defer mu.Unlock()
		if current == nil {
			select {
			case offReads <- struct{}{}:
			default:
			}
		}
		return current, nil
	}
	startExporter(t, e)
	waitEvent(t, "an export to the first endpoint", first.delivered)
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelWait()
	firstPipeline, err := e.waitLive(waitCtx)
	if err != nil {
		t.Fatal(err)
	}
	assertShutdown := func(p *pipeline) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := p.provider.ForceFlush(ctx); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
			t.Fatalf("previous provider flush: %v, want reader shutdown", err)
		}
	}

	setConfig(&Config{Endpoint: second.srv.URL, Headers: map[string]string{"x-team": "two"}})
	waitEvent(t, "an export to the second endpoint", second.delivered)
	assertShutdown(firstPipeline)
	secondPipeline, err := e.waitLive(waitCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.snapshot()[0].header.Get("X-Team"); got != "two" {
		t.Fatalf("second endpoint got the header %q, want the new one", got)
	}
	// The old provider is shut down before the new one starts, so the first endpoint gets nothing more.
	before := first.count()
	waitEvent(t, "another export to the second endpoint", second.delivered)
	if first.count() != before {
		t.Fatal("the old endpoint still receives exports after the switch")
	}

	setConfig(nil)
	waitEvent(t, "the off configuration to be read", offReads)
	waitEvent(t, "the off configuration to be applied", offReads)
	assertShutdown(secondPipeline)
	stopped := second.count()
	waitEvent(t, "the off configuration to remain applied", offReads)
	if second.count() != stopped {
		t.Fatal("exports continued after the configuration was turned off")
	}
	if configured, lastErr, _ := e.Status(); configured || lastErr != "" || e.Target() != "" {
		t.Fatalf("off state: configured %v, lastErr %q, target %q", configured, lastErr, e.Target())
	}
}

// heldExporter is a metric exporter whose Shutdown does not return until release is closed. Shutdown sends a pipeline's
// final export, so this holds the pipeline in the middle of its last export.
type heldExporter struct {
	entered chan struct{}
	release chan struct{}
}

func (h *heldExporter) Temporality(sdkmetric.InstrumentKind) metricdata.Temporality {
	return metricdata.CumulativeTemporality
}

func (h *heldExporter) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (h *heldExporter) Export(context.Context, *metricdata.ResourceMetrics) error { return nil }

func (h *heldExporter) ForceFlush(context.Context) error { return nil }

func (h *heldExporter) Shutdown(context.Context) error {
	close(h.entered)
	<-h.release
	return nil
}

// Turning export off shuts the last pipeline down, and its final export is still going out until that shutdown returns.
// Status and Target must keep describing the endpoint until then, so a caller that sees export as off knows nothing more is sent.
func TestOffIsReportedOnlyOnceTheLastPipelineHasShutDown(t *testing.T) {
	held := &heldExporter{entered: make(chan struct{}), release: make(chan struct{})}
	p := &pipeline{provider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(held, sdkmetric.WithInterval(time.Hour))))}
	e := &Exporter{live: p, configured: true, target: "http://collector.test:4318"}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		e.stop(p)
	}()
	select {
	case <-held.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the pipeline never began to shut down")
	}
	if configured, _, _ := e.Status(); !configured || e.Target() == "" {
		t.Fatal("export reads as off while the last pipeline is still sending its final export")
	}
	close(held.release)
	<-stopped
	if configured, _, _ := e.Status(); configured || e.Target() != "" {
		t.Fatalf("after the shutdown: configured %v, target %q", configured, e.Target())
	}
}

func TestExportTargetIsLoggedBeforePipelineIsLive(t *testing.T) {
	rc := newReceiver(t)
	cfg := &Config{Endpoint: rc.srv.URL}
	e := &Exporter{Collector: testCollector(t), Config: fixedConfig(cfg), exportEvery: time.Hour, configEvery: time.Hour}
	logged := make(chan struct{})
	var liveAtLog bool
	e.Log = func(msg string) {
		if msg == "telemetry: exporting metrics to "+rc.srv.URL {
			e.mu.Lock()
			liveAtLog = e.live != nil
			e.mu.Unlock()
			close(logged)
		}
	}
	startExporter(t, e)
	waitEvent(t, "the export target log", logged)
	if liveAtLog {
		t.Fatal("pipeline was already live when its export target was logged")
	}
}

func TestFailureIsReportedWithoutHeaderValues(t *testing.T) {
	const header = "Bearer TEST-ONLY-SECRET-42"
	const privateBody = "private-collector-response"
	const failure = "metrics export failed (HTTP 500)"
	rc := newReceiver(t)
	rc.setStatus(http.StatusInternalServerError, privateBody+" "+header)
	logs := &logSink{}
	cfg := &Config{Endpoint: rc.srv.URL, Headers: map[string]string{"authorization": header}}
	e := &Exporter{Env: "lab", Collector: testCollector(t), Config: fixedConfig(cfg), exportEvery: time.Hour, configEvery: time.Hour, Log: logs.add}
	startExporter(t, e)
	for range 2 {
		if err := e.Flush(t.Context()); err == nil || err.Error() != failure {
			t.Errorf("flush returned %q, want %q", err, failure)
		}
	}

	configured, lastErr, lastOK := e.Status()
	if !configured || !lastOK.IsZero() {
		t.Fatalf("configured %v, lastOK %v after a failed export", configured, lastOK)
	}
	if lastErr != failure {
		t.Errorf("last error %q, want %q", lastErr, failure)
	}
	if e.Target() != rc.srv.URL {
		t.Fatalf("target %q, want %q", e.Target(), rc.srv.URL)
	}

	rc.setStatus(0, "")
	if err := e.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, lastErr, lastOK := e.Status(); lastErr != "" || lastOK.IsZero() {
		t.Errorf("status after recovery: last error %q, last OK %v", lastErr, lastOK)
	}
	want := []string{"telemetry: exporting metrics to " + rc.srv.URL, "telemetry: export failed: " + failure, "telemetry: export succeeded again"}
	if got := logs.lines(); !slices.Equal(got, want) {
		t.Errorf("logs %q, want %q", got, want)
	}
}

type failingMetricExporter struct {
	heldExporter
	err error
}

func (f failingMetricExporter) Export(context.Context, *metricdata.ResourceMetrics) error {
	return f.err
}
func (f failingMetricExporter) Shutdown(context.Context) error { return nil }

func TestSDKDoesNotPrintReportedMetricFailures(t *testing.T) {
	const childMode = "KEDGR_TEST_METRIC_SDK"
	const privateBody = "private-periodic-collector-response"
	const privateSDK = "private-unrelated-sdk-error"
	const privateHeader = "private-sdk-header-bearer"
	if os.Getenv(childMode) == "1" {
		logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
		sink := func(msg string) { logger.Info(msg) }
		InstallSDKLogging(sink)
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20"+privateHeader+"-common%ZZ")
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_HEADERS", "Authorization=Bearer%20"+privateHeader+"-metrics%ZZ")
		exporter, err := otlpmetrichttp.New(t.Context(), otlpmetrichttp.WithEndpointURL("http://127.0.0.1:1/v1/metrics"))
		if err != nil {
			t.Fatal(err)
		}
		if err := exporter.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			p := &pipeline{}
			e := &Exporter{live: p, Log: sink}
			const endpoint = "http://collector.test/v1/metrics"
			r := &reporter{
				Exporter: &failingMetricExporter{err: errors.New("failed to upload metrics: failed to send metrics to " + endpoint + ": 500 Internal Server Error (body: " + privateBody + ")")},
				endpoint: endpoint,
				report:   func(err error) { e.report(p, err) },
			}
			reader := sdkmetric.NewPeriodicReader(r, sdkmetric.WithInterval(time.Second))
			p.provider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			defer e.stop(p)
			// Advance the fake clock across a periodic export, then wait for the SDK to handle its error.
			<-time.NewTimer(time.Second).C
			synctest.Wait()
			otel.Handle(fmt.Errorf("wrapped export: %w", metricExportFailure{status: 500}))
			otel.Handle(fmt.Errorf("outer: %w", errors.New(privateSDK)))
		})
		if !t.Failed() {
			os.Exit(0)
		}
		return
	}

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSDKDoesNotPrintReportedMetricFailures$")
	child.Env = append(os.Environ(), childMode+"=1")
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("SDK subprocess: %v\n%s", err, output)
	}
	var messages []string
	for _, line := range bytes.Split(output, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record struct {
			Message string `json:"msg"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Errorf("non-JSON output: %s", line)
			continue
		}
		messages = append(messages, record.Message)
	}
	want := []string{"telemetry: export failed: metrics export failed (HTTP 500)", "telemetry: SDK failure"}
	if !slices.Equal(messages, want) || bytes.Contains(output, []byte(privateBody)) ||
		bytes.Contains(output, []byte(privateSDK)) || bytes.Contains(output, []byte(privateHeader)) {
		t.Errorf("SDK output %s, want only %q", output, want)
	}
}

func TestConfigErrorsAreReportedAndExportNothing(t *testing.T) {
	cases := map[string]struct {
		config func(context.Context) (*Config, error)
		want   string
	}{
		"missing secret": {
			config: func(context.Context) (*Config, error) { return nil, errors.New("OTLP headers secret missing") },
			want:   "OTLP headers secret missing",
		},
		"invalid endpoint": {
			config: fixedConfig(&Config{Endpoint: "ftp://collector:4318"}),
			want:   "OTLP endpoint must be an http or https URL",
		},
	}
	for name, tc := range cases {
		reported := make(chan struct{}, 1)
		e := &Exporter{Env: "lab", Config: tc.config, exportEvery: 20 * time.Millisecond, configEvery: time.Hour, Log: func(string) { reported <- struct{}{} }}
		startExporter(t, e)
		waitEvent(t, name, reported)
		configured, lastErr, _ := e.Status()
		if configured || !strings.HasPrefix(lastErr, tc.want) {
			t.Fatalf("%s: configured %v, lastErr %q", name, configured, lastErr)
		}
	}
}

func TestNoConfigFunctionMeansNoExport(t *testing.T) {
	e := &Exporter{Env: "lab", exportEvery: 20 * time.Millisecond, configEvery: time.Hour}
	startExporter(t, e)
	if configured, lastErr, lastOK := e.Status(); configured || lastErr != "" || !lastOK.IsZero() {
		t.Fatalf("status %v %q %v without a config function", configured, lastErr, lastOK)
	}
}

func TestRunReturnsAfterCancelAfterFinalFlush(t *testing.T) {
	rc := newReceiver(t)
	cfg := &Config{Endpoint: rc.srv.URL}
	e := &Exporter{Env: "lab", Collector: testCollector(t), Config: fixedConfig(cfg), exportEvery: time.Hour, configEvery: time.Hour}
	cancel, done := startExporter(t, e)
	waitCtx, stopWaiting := context.WithTimeout(t.Context(), 15*time.Second)
	defer stopWaiting()
	if _, err := e.waitLive(waitCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after its context was canceled")
	}
	// The export interval is an hour, so the only export is the final flush on shutdown.
	if rc.count() == 0 {
		t.Fatal("the final flush sent nothing")
	}
}
