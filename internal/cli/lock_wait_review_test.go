package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestLockWaitAlreadyFree(t *testing.T) {
	for _, retryStatus := range []int{http.StatusOK, http.StatusConflict} {
		t.Run(fmt.Sprint(retryStatus), func(t *testing.T) {
			base, _ := url.Parse("http://agent.invalid")
			var requests []string
			locks := 0
			client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
				status, data := http.StatusOK, `{"locked":false}`
				if r.URL.Path == "/v1/lock" {
					locks++
				} else {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					requests = append(requests, string(b))
					status, data = http.StatusConflict, `{"code":"conflict","message":"environment or request conflict"}`
					if len(requests) == 2 && retryStatus == http.StatusOK {
						status, data = http.StatusOK, `{"ok":true}`
					} else if len(requests) > 2 {
						status, data = http.StatusInternalServerError, `{"message":"too many retries"}`
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data)), Request: r}, nil
			})}
			var out, errs bytes.Buffer
			code := sendCommand(t.Context(), client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, commandFlags{lockWait: "2m"}, "deploy", &out, &errs)
			want := 0
			if retryStatus == http.StatusConflict {
				want = 1
			}
			if code != want || len(requests) != 2 || requests[0] != requests[1] || locks != 1 {
				t.Fatalf("exit=%d requests=%v locks=%d out=%q err=%q", code, requests, locks, out.String(), errs.String())
			}
		})
	}
	t.Run("incomplete", lockWaitIncompleteStatus)
}

func lockWaitIncompleteStatus(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"locked":null}`, `{"Locked":false}`, `{"locked":"false"}`} {
		t.Run(body, func(t *testing.T) {
			base, _ := url.Parse("http://agent.invalid")
			requests := 0
			client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
				status, data := http.StatusOK, body
				if r.URL.Path == "/v1/deploys" {
					requests++
					if requests == 1 {
						status, data = http.StatusConflict, `{"code":"conflict","message":"environment or request conflict"}`
					} else {
						data = `{"ok":true}`
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data)), Request: r}, nil
			})}
			var out, errs bytes.Buffer
			code := sendCommand(t.Context(), client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, commandFlags{lockWait: "2m"}, "deploy", &out, &errs)
			if code != 1 || requests != 1 || out.Len() != 0 || errs.String() != "invalid agent response\n" {
				t.Fatalf("exit=%d requests=%d out=%q err=%q", code, requests, out.String(), errs.String())
			}
		})
	}
}

func TestLockWaitJSONMalformedEvent(t *testing.T) {
	base, _ := url.Parse("http://agent.invalid")
	requests := 0
	client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, ""
		switch r.URL.Path {
		case "/v1/deploys":
			requests++
			status, body = http.StatusConflict, `{"code":"conflict","message":"environment or request conflict"}`
		case "/v1/lock":
			body = `{"locked":true,"holder":"alice","operation_id":"holder-op"}`
		case "/v1/operations/holder-op/events":
			body = "event: terminal\n\n"
		default:
			return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	var out, errs bytes.Buffer
	code := sendCommand(t.Context(), client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, commandFlags{lockWait: "2m", json: true}, "deploy", &out, &errs)
	if code != 1 || requests != 1 || out.Len() != 0 || errs.String() != "invalid agent response\n" {
		t.Fatalf("exit=%d requests=%d out=%q err=%q", code, requests, out.String(), errs.String())
	}
}

func TestLockWaitJSONConnectionFailure(t *testing.T) {
	for _, stage := range []string{"lock status", "events", "retry"} {
		t.Run(stage, func(t *testing.T) {
			base, _ := url.Parse("http://agent.invalid")
			requests := 0
			client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, ""
				switch r.URL.Path {
				case "/v1/deploys":
					requests++
					if requests == 2 && stage == "retry" {
						return nil, syscall.ECONNREFUSED
					}
					status, body = http.StatusConflict, `{"code":"conflict","message":"environment or request conflict"}`
				case "/v1/lock":
					if stage == "lock status" {
						return nil, syscall.ECONNREFUSED
					}
					body = `{"locked":true,"holder":"alice","operation_id":"holder-op"}`
				case "/v1/operations/holder-op/events":
					if stage == "events" {
						return nil, syscall.ECONNREFUSED
					}
					body = "event: terminal\ndata: {}\n\n"
				default:
					return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			var out, errs bytes.Buffer
			code := sendCommand(t.Context(), client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, commandFlags{lockWait: "2m", json: true}, "deploy", &out, &errs)
			checkConnectionResult(t, code, &out, &errs, true, "agent.invalid:80", "connection refused")
			want := 1
			if stage == "retry" {
				want = 2
			}
			if requests != want {
				t.Errorf("requests=%d, want %d", requests, want)
			}
		})
	}
}

func TestLockWaitAdmissionResponseAfterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base, _ := url.Parse("http://agent.invalid")
		entered := make(chan struct{})
		release := make(chan struct{})
		done := make(chan int, 1)
		finished := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); close(release); <-finished }()
		requests := 0
		client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
			status, data := http.StatusOK, ""
			switch r.URL.Path {
			case "/v1/deploys":
				requests++
				if requests == 1 {
					status, data = 409, `{"code":"conflict","message":"environment or request conflict"}`
				} else {
					close(entered)
					select {
					case <-release:
						status, data = 202, `{"operation_id":"new-op","events_url":"/v1/operations/new-op/events"}`
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
			case "/v1/lock":
				data = `{"locked":true,"holder":"alice","operation_id":"holder-op"}`
			case "/v1/operations/holder-op/events":
				data = "event: terminal\ndata: {}\n\n"
			case "/v1/operations/new-op/events":
				data = "id: 1\nevent: succeeded\ndata: {}\n\nevent: terminal\ndata: {}\n\n"
			case "/v1/operations/new-op":
				data = `{"state":"succeeded"}`
			default:
				return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
			}
			return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data)), Request: r}, nil
		})}
		var out, errs bytes.Buffer
		go func() {
			defer close(finished)
			done <- sendCommand(ctx, client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, commandFlags{lockWait: "2m"}, "deploy", &out, &errs)
		}()
		select {
		case <-entered:
		case <-finished:
			t.Fatalf("command stopped before retry: %q", errs.String())
		case <-time.After(5 * time.Minute):
			t.Fatal("retry did not start")
		}
		<-time.After(2*time.Minute + time.Second)
		synctest.Wait()
		select {
		case code := <-done:
			t.Fatalf("command stopped before admission response: exit=%d err=%q", code, errs.String())
		default:
		}
		select {
		case release <- struct{}{}:
		case <-finished:
			t.Fatal("command stopped before admission was released")
		case <-time.After(5 * time.Minute):
			t.Fatal("retry did not accept admission release")
		}
		synctest.Wait()
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("exit=%d out=%q err=%q", code, out.String(), errs.String())
			}
		case <-time.After(5 * time.Minute):
			t.Fatal("command did not finish")
		}
	})
}

func TestLockWaitRejectsExplicitInvalidDuration(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "unexpected", 500) }))
	defer server.Close()
	config := ingressCLIConfig(t, server.URL)
	for _, value := range []string{"", "0s", "-1s", "nope"} {
		t.Run(fmt.Sprintf("value=%q", value), func(t *testing.T) {
			calls.Store(0)
			var out, errs bytes.Buffer
			code := Run([]string{"restart", "web", "-e", "dev", "--config", config, "--lock-wait", value}, &out, &errs)
			if code != 2 || !strings.Contains(errs.String(), "--lock-wait requires a positive duration") || calls.Load() != 0 {
				t.Fatalf("exit=%d requests=%d out=%q err=%q", code, calls.Load(), out.String(), errs.String())
			}
		})
	}
}

func TestLockWaitBatchJSONPreservesConnectionFailure(t *testing.T) {
	var calls atomic.Int32
	agent := &fakeDeployAgent{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/deploys"):
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"code":"conflict","message":"environment or request conflict"}`)
				return
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		case strings.HasSuffix(r.URL.Path, "/lock"):
			fmt.Fprint(w, `{"locked":true,"holder":"alice","operation_id":"holder-op"}`)
		case strings.HasSuffix(r.URL.Path, "/operations/holder-op/events"):
			fmt.Fprint(w, "event: terminal\ndata: {}\n\n")
		default:
			agent.serve(w, r)
		}
	}))
	defer server.Close()
	config := ingressCLIConfig(t, server.URL)
	var out, errs bytes.Buffer
	code := Run([]string{"deploy", "--version", "api=" + fieldDiffImage, "--manifest-dir", apiManifestDir(t), "-e", "dev", "--config", config, "--lock-wait", "2m", "--json"}, &out, &errs)
	var doc struct {
		Apps []deployAllEntry `json:"apps"`
	}
	var result struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Apps) != 1 {
		t.Fatalf("exit=%d out=%q err=%q decode=%v", code, out.String(), errs.String(), err)
	}
	entry := doc.Apps[0]
	u, _ := url.Parse(server.URL)
	if code != 1 || calls.Load() != 2 || entry.App != "api" || entry.Exit == nil || *entry.Exit != 1 || json.Unmarshal(entry.Result, &result) != nil || result.Code != "agent_connection_failed" || result.Reason != "agent connection failed at "+u.Host+": connection failed" {
		t.Fatalf("exit=%d calls=%d entry=%+v result=%+v stderr=%q", code, calls.Load(), entry, result, errs.String())
	}
}
