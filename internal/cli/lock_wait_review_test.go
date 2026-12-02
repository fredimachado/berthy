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
	"slices"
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
			want, wantLocks := 0, 1
			if retryStatus == http.StatusConflict {
				want = 1
				wantLocks = 2 // the refusal reads the lock again to name its holder
			}
			if code != want || len(requests) != 2 || requests[0] != requests[1] || locks != wantLocks {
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

// lockWaitBatchClient answers deploy-all through the fake agent: the first deploy is refused because another operation holds the
// lock, which has ended when the CLI looks; every later deploy loses its answer.
func lockWaitBatchClient(t *testing.T, calls *int, bodies *[]string) {
	t.Helper()
	old := newDeploymentHTTPClient
	t.Cleanup(func() { newDeploymentHTTPClient = old })
	agent := &fakeDeployAgent{}
	newDeploymentHTTPClient = func() *http.Client {
		return &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch {
			case strings.HasSuffix(r.URL.Path, "/deploys"):
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				*bodies = append(*bodies, string(b))
				if *calls++; *calls > 1 {
					return nil, io.ErrUnexpectedEOF
				}
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"code":"conflict","message":"environment or request conflict"}`)
			case strings.HasSuffix(r.URL.Path, "/lock"):
				fmt.Fprint(w, `{"locked":true,"holder":"alice","operation_id":"holder-op"}`)
			case strings.HasSuffix(r.URL.Path, "/operations/holder-op/events"):
				fmt.Fprint(w, "event: terminal\ndata: {}\n\n")
			default:
				agent.serve(w, r)
			}
			return w.Result(), nil
		})}
	}
}

// Deploy-all with --lock-wait: the retry after the lock frees loses every answer, and the app's result names the request id the
// agent may have admitted.
func TestLockWaitBatchJSONPreservesConnectionFailure(t *testing.T) {
	for _, asJSON := range []bool{true, false} {
		t.Run(map[bool]string{true: "json", false: "human"}[asJSON], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls int
				var bodies []string
				lockWaitBatchClient(t, &calls, &bodies)
				config := ingressCLIConfig(t, "http://agent.invalid")
				args := []string{"deploy", "--version", "api=" + fieldDiffImage, "--manifest-dir", apiManifestDir(t), "-e", "dev", "--config", config, "--lock-wait", "2m"}
				if asJSON {
					args = append(args, "--json")
				}
				var out, errs bytes.Buffer
				code := Run(args, &out, &errs)
				var sent struct {
					RequestID string `json:"request_id"`
				}
				if code != 1 || calls != 4 || json.Unmarshal([]byte(bodies[0]), &sent) != nil || len(sent.RequestID) != 32 || slices.ContainsFunc(bodies, func(b string) bool { return b != bodies[0] }) {
					t.Fatalf("exit=%d calls=%d bodies=%q stdout=%q stderr=%q", code, calls, bodies, out.String(), errs.String())
				}
				if !asJSON {
					want := resendDiagnostic + "\nrequest id: " + sent.RequestID + "\n" + followGuidance + "\n"
					if !strings.Contains(errs.String(), want) {
						t.Fatalf("stderr %q, want it to contain %q", errs.String(), want)
					}
					return
				}
				var doc struct {
					Apps []deployAllEntry `json:"apps"`
				}
				var result struct {
					Code      string `json:"code"`
					Reason    string `json:"reason"`
					RequestID string `json:"request_id"`
				}
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Apps) != 1 {
					t.Fatalf("exit=%d out=%q err=%q decode=%v", code, out.String(), errs.String(), err)
				}
				entry := doc.Apps[0]
				if entry.App != "api" || entry.Exit == nil || *entry.Exit != 1 || json.Unmarshal(entry.Result, &result) != nil || result.Code != "agent_connection_failed" || result.Reason != "agent connection failed at agent.invalid:80: connection failed" || result.RequestID != sent.RequestID {
					t.Fatalf("entry=%+v result=%+v stderr=%q", entry, result, errs.String())
				}
			})
		})
	}
}
