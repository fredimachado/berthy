package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"berthy/internal/logctx"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"
)

// logReceiver is an OTLP/HTTP logs endpoint. It decodes each accepted request and keeps the headers it arrived with.
type logReceiver struct {
	srv *httptest.Server

	mu       sync.Mutex
	status   int
	requests []receivedLogs
}

type receivedLogs struct {
	header  http.Header
	request *collogspb.ExportLogsServiceRequest
}

func newLogReceiver(t *testing.T) *logReceiver {
	t.Helper()
	rc := &logReceiver{}
	rc.srv = httptest.NewServer(http.HandlerFunc(rc.serve))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *logReceiver) serve(w http.ResponseWriter, r *http.Request) {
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
	if r.Method != http.MethodPost || r.URL.Path != "/v1/logs" {
		http.NotFound(w, r)
		return
	}
	if rc.status != 0 {
		w.WriteHeader(rc.status)
		_, _ = io.WriteString(w, "rejected")
		return
	}
	var req collogspb.ExportLogsServiceRequest
	if err := proto.Unmarshal(body, &req); err != nil {
		http.Error(w, "not OTLP protobuf", http.StatusBadRequest)
		return
	}
	rc.requests = append(rc.requests, receivedLogs{header: r.Header.Clone(), request: &req})
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

// records flattens the received requests into their log records.
func (rc *logReceiver) records() []*logspb.LogRecord {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var out []*logspb.LogRecord
	for _, rq := range rc.requests {
		for _, rl := range rq.request.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				out = append(out, sl.GetLogRecords()...)
			}
		}
	}
	return out
}

func (rc *logReceiver) first() receivedLogs {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.requests[0]
}

func sampleRecord(body string) LogRecord {
	return LogRecord{
		Time:     time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC),
		Severity: SeverityWarn,
		Body:     body,
		Attrs:    []Attr{String("berthy.environment", "prod"), String("berthy.app", "api"), Int("berthy.operation.duration_ms", 48000)},
	}
}

func TestLogsPostsProtobufRecordsWithHeadersAndResource(t *testing.T) {
	rc := newLogReceiver(t)
	cfg := &Config{Endpoint: rc.srv.URL, Headers: map[string]string{"authorization": "Bearer TEST-ONLY-2"}}
	l := &Logs{Project: "demo", Env: "lab", Config: fixedConfig(cfg)}
	l.Emit(t.Context(), sampleRecord("deploy started"))
	l.Emit(t.Context(), LogRecord{Time: time.Date(2026, 11, 18, 10, 0, 48, 0, time.UTC), Severity: SeverityInfo, Body: "deploy succeeded"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l.Run(ctx)

	req := rc.first()
	if got := req.header.Get("Authorization"); got != "Bearer TEST-ONLY-2" {
		t.Fatal("the authorization header from the secret did not arrive")
	}
	if got := req.header.Get("Content-Type"); got != "application/x-protobuf" {
		t.Fatalf("content type %q", got)
	}
	resource := map[string]string{}
	for _, kv := range req.request.GetResourceLogs()[0].GetResource().GetAttributes() {
		resource[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if resource["berthy.project"] != "demo" || resource["service.name"] != "berthy-agent" || resource["deployment.environment.name"] != "lab" || resource["host.name"] == "" {
		t.Fatalf("resource %v", resource)
	}
	recs := rc.records()
	first, second := recs[0], recs[1]
	if first.GetBody().GetStringValue() != "deploy started" || first.GetSeverityNumber() != logspb.SeverityNumber_SEVERITY_NUMBER_WARN || first.GetSeverityText() != "WARN" {
		t.Fatalf("first record %v", first)
	}
	if first.GetTimeUnixNano() != uint64(time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC).UnixNano()) {
		t.Fatalf("time %d", first.GetTimeUnixNano())
	}
	attrs := map[string]string{}
	var duration int64
	for _, kv := range first.GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
		if kv.GetKey() == "berthy.operation.duration_ms" {
			duration = kv.GetValue().GetIntValue()
		}
	}
	if attrs["berthy.environment"] != "prod" || attrs["berthy.app"] != "api" || duration != 48000 {
		t.Fatalf("attributes %v duration %d", attrs, duration)
	}
	if second.GetBody().GetStringValue() != "deploy succeeded" || second.GetSeverityNumber() != logspb.SeverityNumber_SEVERITY_NUMBER_INFO || second.GetSeverityText() != "INFO" {
		t.Fatalf("second record %v", second)
	}
}

func TestLogsSendsNothingWithoutAConfiguration(t *testing.T) {
	var attempts atomic.Int32
	previous := http.DefaultClient.Transport
	http.DefaultClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		attempts.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	t.Cleanup(func() { http.DefaultClient.Transport = previous })
	for _, withConfig := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			read := make(chan struct{}, 1)
			l := &Logs{Env: "lab"}
			if withConfig {
				l.Config = func(context.Context) (*Config, error) { read <- struct{}{}; return nil, nil }
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); l.Run(ctx) }()
			defer func() { cancel(); <-done }()
			l.Emit(ctx, sampleRecord("deploy started"))
			synctest.Wait()
			if withConfig {
				select {
				case <-read:
				default:
					t.Fatal("configuration was not read while running")
				}
			}
			if len(l.q()) != 0 {
				t.Fatal("record was not processed while running")
			}
			cancel()
			<-done
			if n := attempts.Load(); n != 0 {
				t.Fatalf("%d HTTP attempts without configuration (Config present: %v)", n, withConfig)
			}
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLogsFullQueueDropsInsteadOfBlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&output, nil)).With("project", "demo", "environment", "lab")
		l := &Logs{Env: "lab", Log: logger}
		ctx := logctx.With(t.Context(), logger.With("operation_id", "op123", "operation_kind", "deploy", "actor", "ci"))
		for range logQueueSize + 100 {
			l.Emit(ctx, sampleRecord("deploy started"))
		}
		if n := len(l.q()); n != logQueueSize {
			t.Fatalf("%d records queued, want %d", n, logQueueSize)
		}
		var record map[string]string
		if err := json.Unmarshal(output.Bytes(), &record); err != nil || record["msg"] != "telemetry: log queue is full, records are dropped" {
			t.Fatalf("expected one queue-full notice, got %q: %v", output.String(), err)
		}
		if record["operation_id"] != "op123" || record["operation_kind"] != "deploy" || record["actor"] != "ci" ||
			record["project"] != "demo" || record["environment"] != "lab" {
			t.Errorf("queue-full notice lost operation identity: %s", output.String())
		}
	})
}

func TestLogsFailureIsLoggedWithoutHeaderValues(t *testing.T) {
	rc := newLogReceiver(t)
	rc.status = http.StatusInternalServerError
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil)).With("project", "demo", "environment", "lab")
	cfg := &Config{Endpoint: rc.srv.URL, Headers: map[string]string{"authorization": "Bearer TEST-ONLY-3"}}
	l := &Logs{Env: "lab", Config: fixedConfig(cfg), Log: logger}
	ctx := logctx.With(t.Context(), logger.With("operation_id", "op123", "operation_kind", "deploy", "actor", "ci"))
	l.Emit(ctx, sampleRecord("deploy started"))
	select {
	case first := <-l.q():
		l.send(l.collect(first))
	default:
		t.Fatal("no log record was queued")
	}
	var record map[string]string
	if err := json.Unmarshal(output.Bytes(), &record); err != nil || record["msg"] != "telemetry: log export failed: log export answered with status 500" {
		t.Fatalf("expected one log export failure, got %q: %v", output.String(), err)
	}
	if record["project"] != "demo" || record["environment"] != "lab" {
		t.Errorf("log export failure has the wrong scope: %s", output.String())
	}
	for _, attr := range []string{"operation_id", "operation_kind", "actor"} {
		if _, found := record[attr]; found {
			t.Errorf("log export failure carries %s", attr)
		}
	}
	if strings.Contains(output.String(), "TEST-ONLY-3") || strings.Contains(output.String(), "/v1/logs") {
		t.Fatal("log export failure leaks the header value or path")
	}
}

func TestLogsTransportFailureUsesAFixedNotice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", ":private-log-transport")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	var output bytes.Buffer
	l := &Logs{Config: fixedConfig(&Config{Endpoint: server.URL}), Log: slog.New(slog.NewJSONHandler(&output, nil))}
	batch := []LogRecord{sampleRecord("deploy started")}
	l.send(batch)
	l.send(batch)
	var record map[string]string
	if err := json.Unmarshal(output.Bytes(), &record); err != nil || record["msg"] != "telemetry: log export failed: log export transport failed" {
		t.Errorf("expected one fixed transport failure notice, got %q: %v", output.String(), err)
	}
}

func TestLogsRunFlushesWhatIsQueuedWhenItsContextEnds(t *testing.T) {
	rc := newLogReceiver(t)
	l := &Logs{Env: "lab", Config: fixedConfig(&Config{Endpoint: rc.srv.URL})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.Emit(ctx, sampleRecord("deploy started"))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		l.Run(ctx)
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	if n := len(rc.records()); n != 1 {
		t.Fatalf("%d records flushed, want 1", n)
	}
}
