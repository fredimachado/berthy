package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/logctx"
)

// syncBuffer is a bytes.Buffer that several goroutines may write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestNodeKeepsACutAnswerOutOfTheLogs has Docker fail an answer after its headers, with a trailer line that does not parse
// and carries a marker. The proxy's error text would hold that line; neither the node's log nor the log package's default
// output does. The node logs one fixed line for the cut answer.
func TestNodeKeepsACutAnswerOutOfTheLogs(t *testing.T) {
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // the test reads what the node made of the answer
		_, _ = brw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n[]\r\n0\r\nS3CR3T trailer\r\n\r\n")
		_ = brw.Flush() // the test reads what the node made of the answer
	}))
	t.Cleanup(docker.Close)
	dial := func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", docker.Listener.Addr().String())
	}
	var std, nodeLog syncBuffer
	previous := log.Writer()
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(previous) })
	logger := slog.New(slog.NewJSONHandler(&nodeLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := newTestHandler(t, dial, fakeHost{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(logctx.With(r.Context(), logger)))
	}))
	t.Cleanup(srv.Close)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/v1.44/containers/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", bearer(testToken))
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body) // the answer is cut; the logs are what the test checks
	resp.Body.Close()            //nolint:errcheck // as above
	srv.Close()                  // joins the node's handler before the logs are read

	if strings.Contains(std.String(), "S3CR3T") || strings.Contains(nodeLog.String(), "S3CR3T") || std.String() != "" {
		t.Fatalf("a log holds the cut answer's text:\nlog package: %s\nnode: %s", std.String(), nodeLog.String())
	}
	var got []string
	for line := range strings.Lines(nodeLog.String()) {
		var record struct{ Level, Msg, Method, Route string }
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		got = append(got, record.Level+" "+record.Msg+" "+record.Method+" "+record.Route)
	}
	want := []string{
		"DEBUG node answered a request GET v1.44/containers/json",
		"WARN node lost Docker's answer midway GET v1.44/containers/json",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("node log\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
