package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDeployRefusalNamesTheLockHolder(t *testing.T) {
	const refusal = "agent returned HTTP 409: environment or request conflict\n"
	const token = "s3cret-agent-token"
	for _, tc := range []struct {
		name, cmd  string
		lockStatus int
		lockBody   string
		want       string // stderr after the refusal line
		reads      int
	}{
		{"run", "deploy", 200, `{"locked":true,"holder":"ci","reason":"deploy","operation_id":"","run":{"apps":2,"done":1}}`, "deploy lock held by ci: deploy (deploy of 2 apps, 1 done)\n", 1},
		{"operation", "deploy", 200, `{"locked":true,"holder":"alice ` + token + `","reason":"deploy","operation_id":"op-1"}`, "deploy lock held by alice [redacted]: deploy (operation op-1)\n", 1},
		{"manual", "deploy", 200, `{"locked":true,"holder":"alice","reason":"maintenance","operation_id":""}`, "deploy lock held by alice: maintenance\n", 1},
		{"free", "deploy", 200, `{"locked":false}`, "", 1},
		{"read-fails", "deploy", 500, `{"code":"internal","message":"internal error"}`, "", 1},
		{"other-command", "rollback", 200, `{"locked":true,"holder":"ci","reason":"deploy","operation_id":"op-1"}`, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parseDeploymentArgs(tc.cmd, nil)
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
				reply := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				}
				switch {
				case r.Method == http.MethodPost:
					return reply(409, `{"code":"conflict","message":"environment or request conflict"}`)
				case r.URL.Path == "/v1/lock":
					reads++
					return reply(tc.lockStatus, tc.lockBody)
				}
				return nil, fmt.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			})}
			base, _ := url.Parse("http://agent.invalid")
			var out, errs bytes.Buffer
			code := sendCommand(context.Background(), client, base, "/v1/", token, "POST", "deploys", map[string]string{"request_id": "same"}, f, tc.cmd, &out, &errs)
			if code != 1 || errs.String() != refusal+tc.want || reads != tc.reads {
				t.Fatalf("exit=%d reads=%d stderr=%q, want %q", code, reads, errs.String(), refusal+tc.want)
			}
		})
	}
}

// A refused promote carries the source environment's token besides the active one, and a command may carry entered values:
// the holder line hides each of them, like the refusal line above it.
func TestLockHolderRedactsTheRefusalValues(t *testing.T) {
	const token, source, entered = "s3cret-agent-token", "s3cret-source-token", "s3cret-entered-value"
	f, err := parseDeploymentArgs("deploy", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.redactToken = source
	client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
		reply := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
		switch {
		case r.Method == http.MethodPost:
			return reply(409, `{"code":"conflict","message":"environment or request conflict"}`)
		case r.URL.Path == "/v1/lock":
			return reply(200, `{"locked":true,"holder":"ci `+entered+`","reason":"deploy `+source+`","operation_id":"op-`+entered+`"}`)
		}
		return nil, fmt.Errorf("unexpected %s %s", r.Method, r.URL.Path)
	})}
	base, _ := url.Parse("http://agent.invalid")
	var out, errs bytes.Buffer
	code := sendCommand(context.Background(), client, base, "/v1/", token, "POST", "deploys", map[string]string{"request_id": "same"}, f, "deploy", &out, &errs, entered)
	want := "deploy lock held by ci [redacted]: deploy [redacted] (operation op-[redacted])\n"
	if code != 1 || !strings.HasSuffix(errs.String(), want) || strings.Contains(errs.String(), "s3cret") {
		t.Fatalf("exit=%d stderr=%q, want it to end with %q and hold no secret", code, errs.String(), want)
	}
}

func TestLockStatusShowsRunProgress(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"run", `{"locked":true,"holder":"ci","run":{"apps":3,"done":2}}`, "run: deploy of 3 apps, 2 done\n"},
		// A run the CLI cannot read is shown as the agent sent it.
		{"unreadable", `{"locked":true,"holder":"ci","run":{"apps":3,"done":2.5}}`, "run: \n  apps: 3\n  done: 2.5\n"},
		{"extra-field", `{"locked":true,"holder":"ci","run":{"apps":3,"done":2,"next":"web"}}`, "run: \n  apps: 3\n  done: 2\n  next: web\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := printResponseShape(&out, &errs, []byte(tc.body), false, shapeLock); code != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("exit=%d out=%q err=%q, want %q", code, out.String(), errs.String(), tc.want)
			}
		})
	}
}
