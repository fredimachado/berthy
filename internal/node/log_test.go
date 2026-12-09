package node

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/logctx"
	"kedgr/internal/nodeproto"
)

// TestNodeLogsNoSecrets sends refused and forwarded requests that carry the token, a secret in the body, a header and a
// path ID. The log has one line per refusal and a debug line for the forwarded request, and none of those values.
func TestNodeLogsNoSecrets(t *testing.T) {
	d := scopedDocker(t)
	foreignID := strings.Repeat("9a", 32)
	d.addContainer(foreignID, nil, "s3cr3t-db")
	h := newTestHandler(t, d.dial, fakeHost{})
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	labels := `"Labels":{"kedgr.project":"shop","kedgr.environment":"prod"}`
	for _, c := range []struct {
		method, target, body, token string
		status                      int
	}{
		{"POST", "/v1.44/containers/create?name=s3cr3t", `{"Image":"app","Env":["PASSWORD=s3cr3t"]}`, bearer(testToken), http.StatusForbidden},
		{"GET", "/v1.44/containers/s3cr3t-db/json", "", bearer(testToken), http.StatusForbidden},
		{"GET", "/v1.44/secrets/s3cr3t", "", bearer(testToken), http.StatusForbidden},
		{"GET", "/v1.44/containers/json?filters=s3cr3t", "", bearer([]byte("s3cr3t")), http.StatusUnauthorized},
		{"POST", "/v1.44/volumes/create", `{"Name":"data2",` + labels + `,"DriverOpts":{"password":"s3cr3t"}}`, bearer(testToken), http.StatusCreated},
	} {
		r := httptest.NewRequest(c.method, c.target, strings.NewReader(c.body))
		r.Header.Set("Authorization", c.token)
		r.Header.Set("X-Registry-Auth", "s3cr3t")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(logctx.With(r.Context(), logger)))
		if w.Code != c.status {
			t.Fatalf("%s %s: %d %s, want %d", c.method, c.target, w.Code, w.Body, c.status)
		}
	}

	log := buf.String()
	for _, secret := range []string{"s3cr3t", string(testToken), base64.RawURLEncoding.EncodeToString(testToken), foreignID} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	var got []map[string]any
	for line := range strings.Lines(log) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		delete(record, "time")
		got = append(got, record)
	}
	refused := func(fault, method, route string) map[string]any {
		r := map[string]any{"level": "WARN", "msg": "node refused a request", "fault": fault, "method": method}
		if route != "" {
			r["route"] = route
		}
		return r
	}
	want := []map[string]any{
		refused("scope", "POST", "v1.44/containers/create"),
		refused("scope", "GET", "v1.44/containers/{id}/json"),
		refused("route", "GET", ""),
		refused("token", "GET", ""),
		{"level": "DEBUG", "msg": "node answered a request", "method": "POST", "route": "v1.44/volumes/create", "status": float64(http.StatusCreated)},
	}
	if !slices.EqualFunc(got, want, func(a, b map[string]any) bool { return jsonEqual(t, a, b) }) {
		t.Fatalf("log records\n%v\nwant\n%v", got, want)
	}
}

// TestNodeLogsOnlyKnownMethods sends requests whose method carries a marker, with and without the token. HTTP allows any
// token as a method, so the log names only the methods the node knows and "other" for the rest.
func TestNodeLogsOnlyKnownMethods(t *testing.T) {
	d := scopedDocker(t)
	h := newTestHandler(t, d.dial, fakeHost{})
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, c := range []struct {
		method, token string
		status        int
	}{
		{"S3CR3T", "", http.StatusUnauthorized},
		{"S3CR3T", bearer(testToken), http.StatusForbidden},
		{"get", bearer(testToken), http.StatusForbidden},
	} {
		r := httptest.NewRequest(c.method, "/v1.44/containers/json", nil)
		if c.token != "" {
			r.Header.Set("Authorization", c.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(logctx.With(r.Context(), logger)))
		if w.Code != c.status {
			t.Fatalf("%s: %d %s, want %d", c.method, w.Code, w.Body, c.status)
		}
	}
	var methods []any
	for line := range strings.Lines(buf.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		methods = append(methods, record["method"])
	}
	if want := []any{"other", "other", "other"}; !slices.Equal(methods, want) || strings.Contains(buf.String(), "S3CR3T") {
		t.Fatalf("logged methods %v, want %v:\n%s", methods, want, buf.String())
	}
}

// TestNodeLogsTheRouteOfAFormBodyRefusal refuses a form body on a route that matched, and logs that route's template.
func TestNodeLogsTheRouteOfAFormBodyRefusal(t *testing.T) {
	d := scopedDocker(t)
	h := newTestHandler(t, d.dial, fakeHost{})
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := httptest.NewRequest(http.MethodPost, "/v1.44/containers/create", strings.NewReader("Image=app"))
	r.Header.Set("Authorization", bearer(testToken))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(logctx.With(r.Context(), logger)))
	if w.Code != http.StatusForbidden || fault(t, w) != nodeproto.FaultRoute {
		t.Fatalf("a form body: %d %s", w.Code, w.Body)
	}
	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("log %q: %v", buf.String(), err)
	}
	delete(record, "time")
	want := map[string]any{"level": "WARN", "msg": "node refused a request", "fault": "route", "method": "POST", "route": "v1.44/containers/create"}
	if !jsonEqual(t, record, want) {
		t.Fatalf("log record %v, want %v", record, want)
	}
}

// jsonEqual compares two decoded JSON records by their encoding.
func jsonEqual(t *testing.T, a, b map[string]any) bool {
	t.Helper()
	ea, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	eb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(ea, eb)
}
