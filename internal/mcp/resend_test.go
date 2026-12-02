package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// lostGuidance and givenGuidance are the fixed texts after the connection diagnostic of a change whose every answer was lost:
// with the request id the result returns, and when the request_id given cannot be returned as it is.
const (
	lostGuidance  = ": the agent may have admitted this change; call execute_resource_command again with the same arguments and this request_id to follow it instead of starting another"
	givenGuidance = "the agent may have admitted this change; call execute_resource_command again with the same arguments and the request_id you gave to follow it instead of starting another"
	lostReason    = "agent connection failed at agent.invalid:80: connection failed"
)

// sentPost is one POST the agent received: when, on the virtual clock of the test, and its body.
type sentPost struct {
	at   time.Duration
	body string
}

// resendConfig is an agent at http://agent.invalid. answer gives the reply to the nth POST (from 1), or the transport error
// that loses it; GET operations/op2 answers succeeded. It returns the POSTs the agent received.
func resendConfig(t *testing.T, answer func(n int) (reply, error)) (Config, *[]sentPost) {
	t.Helper()
	u, _ := url.Parse("http://agent.invalid")
	cfg := testConfig(u, "")
	start := time.Now()
	var posts []sentPost
	cfg.HTTP = &http.Client{Transport: watchTransport(func(r *http.Request) (*http.Response, error) {
		var rep reply
		switch {
		case r.Method == http.MethodPost:
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			posts = append(posts, sentPost{at: time.Since(start), body: string(b)})
			if rep, err = answer(len(posts)); err != nil {
				return nil, err
			}
		case r.Method == http.MethodGet && r.URL.Path == base+"operations/op2":
			rep = reply{Status: 200, Body: `{"id":"op2","state":"succeeded"}`}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: rep.Status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(rep.Body))}, nil
	})}
	return cfg, &posts
}

func executeArgs(t *testing.T, cfg Config, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	res, err := connect(t, cfg).CallTool(ctx, &sdk.CallToolParams{Name: "execute_resource_command", Arguments: args})
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	synctest.Wait()
	return res
}

var restartAPI = map[string]any{"resource_name": "api", "command": "restart"}

func admitted(int) (reply, error) {
	return reply{Status: 202, Body: `{"operation_id":"op2","events_url":"` + base + `operations/op2/events"}`}, nil
}

func bodies(posts []sentPost) []string {
	var b []string
	for _, p := range posts {
		b = append(b, p.body)
	}
	return b
}

func times(posts []sentPost) []time.Duration {
	var d []time.Duration
	for _, p := range posts {
		d = append(d, p.at)
	}
	return d
}

func requestIDOf(t *testing.T, body string) string {
	t.Helper()
	var b struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(body), &b); err != nil || b.RequestID == "" {
		t.Fatalf("body %q has no request_id", body)
	}
	return b.RequestID
}

func TestExecuteResendsALostAnswerWithTheSameRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, posts := resendConfig(t, func(n int) (reply, error) {
			if n == 1 {
				return reply{}, io.ErrUnexpectedEOF
			}
			return admitted(n)
		})
		res := executeArgs(t, cfg, restartAPI)
		if len(*posts) != 2 || (*posts)[0].body != (*posts)[1].body || !slices.Equal(times(*posts), []time.Duration{0, time.Second}) {
			t.Fatalf("POSTs at %v with bodies %q, want two identical ones at 0 and 1s", times(*posts), bodies(*posts))
		}
		if got := structured(t, res); res.IsError || got["state"] != "succeeded" || got["operation_id"] != "op2" {
			t.Fatalf("is_error=%t result=%v text=%q", res.IsError, got, text(t, res))
		}
	})
}

func TestExecuteReportsTheRequestIDWhenEveryAnswerIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, posts := resendConfig(t, func(int) (reply, error) { return reply{}, io.ErrUnexpectedEOF })
		res := executeArgs(t, cfg, restartAPI)
		if len(*posts) != 3 || !slices.Equal(times(*posts), []time.Duration{0, time.Second, 3 * time.Second}) || len(slices.Compact(bodies(*posts))) != 1 {
			t.Fatalf("POSTs at %v with bodies %q, want three identical ones at 0, 1s and 3s", times(*posts), bodies(*posts))
		}
		id := requestIDOf(t, (*posts)[0].body)
		got := structured(t, res)
		want := `{"state":"unknown","request_id":"` + id + `"}`
		if !res.IsError || len(got) != 2 || got["state"] != "unknown" || got["request_id"] != id || text(t, res) != lostReason+"\nrequest id "+id+lostGuidance+"\n"+want+"\n" {
			t.Fatalf("is_error=%t structured=%v text=%q", res.IsError, got, text(t, res))
		}
	})
}

// A request_id that holds the token would be returned redacted, which the agent would not know, so it is not returned.
func TestExecuteDoesNotReturnARequestIDThatHoldsTheToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, posts := resendConfig(t, func(int) (reply, error) { return reply{}, io.ErrUnexpectedEOF })
		res := executeArgs(t, cfg, map[string]any{"resource_name": "api", "command": "restart", "request_id": testToken})
		if len(*posts) != 3 || requestIDOf(t, (*posts)[0].body) != testToken {
			t.Fatalf("POSTs %q, want three with the given request_id", bodies(*posts))
		}
		raw, _ := json.Marshal(res)
		got := structured(t, res)
		if !res.IsError || len(got) != 1 || got["state"] != "unknown" || text(t, res) != lostReason+"\n"+givenGuidance+"\n"+`{"state":"unknown"}`+"\n" ||
			strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "[redacted]") {
			t.Fatalf("is_error=%t structured=%v text=%q", res.IsError, got, text(t, res))
		}
	})
}

func TestExecuteContinuesAGivenRequestID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, posts := resendConfig(t, admitted)
		res := executeArgs(t, cfg, map[string]any{"resource_name": "api", "command": "restart", "request_id": "abc-123"})
		if len(*posts) != 1 || requestIDOf(t, (*posts)[0].body) != "abc-123" || res.IsError || structured(t, res)["state"] != "succeeded" {
			t.Fatalf("POSTs %q, is_error=%t text=%q", bodies(*posts), res.IsError, text(t, res))
		}
	})
}

// A dry run admits nothing, so a lost answer is not resent and names no request id to continue with.
func TestExecuteDryRunWithALostAnswerIsSentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		cfg, posts := resendConfig(t, func(int) (reply, error) { return reply{}, io.ErrUnexpectedEOF })
		res := executeArgs(t, cfg, map[string]any{"resource_name": "api", "command": "restart", "dry_run": true})
		raw, _ := json.Marshal(res)
		if len(*posts) != 1 || time.Since(start) != 0 || !res.IsError || text(t, res) != lostReason+"\n" || res.StructuredContent != nil ||
			strings.Contains(string(raw), "request_id") || strings.Contains(string(raw), "request id") {
			t.Fatalf("POSTs %q after %v, is_error=%t result=%s", bodies(*posts), time.Since(start), res.IsError, raw)
		}
	})
}

// A backup run carries no request id, so a lost answer cannot be told from a second run: it is sent once.
func TestExecuteBackupRunIsSentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, posts := resendConfig(t, func(int) (reply, error) { return reply{}, io.ErrUnexpectedEOF })
		res := executeArgs(t, cfg, map[string]any{"command": "backup_run", "backup_name": "x"})
		if len(*posts) != 1 || !res.IsError || text(t, res) != lostReason+"\n" {
			t.Fatalf("POSTs %q, is_error=%t text=%q", bodies(*posts), res.IsError, text(t, res))
		}
	})
}
