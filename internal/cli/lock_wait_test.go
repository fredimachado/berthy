package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestLockWait(t *testing.T) {
	for _, scenario := range []string{"operation", "manual", "timeout", "json", "lease", "lease-progress", "lease-timeout", "lease-operation", "lease-json"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				args := []string{"--lock-wait", "2m"}
				if scenario == "json" || scenario == "lease-json" {
					args = append(args, "--json")
				}
				f, err := parseDeploymentArgs("deploy", args)
				if err != nil {
					t.Fatalf("parse --lock-wait: %v", err)
				}
				base, _ := url.Parse("http://agent.invalid")
				release := make(chan struct{})
				var requests []string
				events, locks := 0, 0
				client := &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
					reply := func(status int, body string) (*http.Response, error) {
						return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
					}
					if strings.HasSuffix(r.URL.Path, "/events") {
						events++
					}
					switch r.URL.Path {
					case "/v1/deploys":
						b, _ := io.ReadAll(r.Body)
						requests = append(requests, string(b))
						// lease-operation: the retry after the operation it followed meets the run's lease again.
						if len(requests) == 1 || scenario == "lease-operation" && len(requests) == 2 {
							return reply(409, `{"code":"conflict","message":"environment or request conflict"}`)
						}
						return reply(200, `{"ok":true}`)
					case "/v1/lock":
						locks++
						switch {
						case scenario == "manual":
							return reply(200, `{"locked":true,"holder":"alice","operation_id":""}`)
						case scenario == "lease-operation" && locks == 2:
							// The run's next app is running; its operation ends at once.
							return reply(200, `{"locked":true,"holder":"ci","reason":"deploy","operation_id":"holder-op"}`)
						case strings.HasPrefix(scenario, "lease"):
							// An idle run lease: the run holds the lock between two apps, with no operation running.
							if scenario != "lease-timeout" && locks > 3 {
								return reply(200, `{"locked":false}`)
							}
							done := 1
							if scenario == "lease-progress" && locks == 3 {
								done = 2
							}
							return reply(200, fmt.Sprintf(`{"locked":true,"holder":"ci","reason":"deploy","operation_id":"","run":{"apps":2,"done":%d}}`, done))
						}
						return reply(200, `{"locked":true,"holder":"alice","operation_id":"holder-op"}`)
					case "/v1/operations/holder-op/events":
						if scenario == "lease-operation" {
							return reply(200, "id: 1\nevent: succeeded\ndata: {}\n\nevent: terminal\ndata: {}\n\n")
						}
						select {
						case <-release:
							return reply(200, "id: 1\nevent: succeeded\ndata: {}\n\nevent: terminal\ndata: {}\n\n")
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					default:
						return nil, fmt.Errorf("unexpected path %s", r.URL.Path)
					}
				})}
				var out, errs bytes.Buffer
				start := time.Now()
				done := make(chan int, 1)
				finished := make(chan struct{})
				ctx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); close(release); <-finished }()
				go func() {
					defer close(finished)
					done <- sendCommand(ctx, client, base, "/v1/", "token", "POST", "deploys", map[string]string{"request_id": "same"}, f, "deploy", &out, &errs)
				}()
				synctest.Wait()
				switch scenario {
				case "operation", "json":
					if len(requests) != 1 || events != 1 {
						t.Fatalf("before terminal: requests=%d events=%d exit/output=%q", len(requests), events, errs.String())
					}
					if scenario == "json" && (out.Len() != 0 || errs.Len() != 0) {
						t.Fatalf("output while waiting: %q %q", out.String(), errs.String())
					}
					select {
					case release <- struct{}{}:
					case <-finished:
						t.Fatal("command stopped before terminal event")
					case <-time.After(5 * time.Minute):
						t.Fatal("event stream did not accept terminal event")
					}
				case "timeout":
					<-time.After(2 * time.Minute)
				}
				synctest.Wait()
				// A lease waiter polls on the fake clock, so the command ends later; the watchdog only fails a command that never ends.
				select {
				case code := <-done:
					switch scenario {
					case "operation", "json":
						if code != 0 || len(requests) != 2 || requests[0] != requests[1] || time.Since(start) != 0 {
							t.Fatalf("exit=%d requests=%v elapsed=%v out=%q err=%q", code, requests, time.Since(start), out.String(), errs.String())
						}
						var result map[string]bool
						if scenario == "json" && (json.Unmarshal(out.Bytes(), &result) != nil || len(result) != 1 || !result["ok"] || errs.Len() != 0) {
							t.Fatalf("json output %q err %q", out.String(), errs.String())
						}
					case "manual":
						if code != 1 || events != 0 || len(requests) != 1 || time.Since(start) != 0 || !strings.Contains(errs.String(), "environment or request conflict") {
							t.Fatalf("exit=%d events=%d requests=%d elapsed=%v", code, events, len(requests), time.Since(start))
						}
					case "timeout":
						if code != 1 || time.Since(start) != 2*time.Minute || !strings.HasSuffix(errs.String(), "deploy lock still held by alice after 2m\n") {
							t.Fatalf("exit=%d elapsed=%v err=%q", code, time.Since(start), errs.String())
						}
					case "lease", "lease-progress":
						lines := 1
						if scenario == "lease-progress" {
							lines = 2
						}
						if code != 0 || len(requests) != 2 || requests[0] != requests[1] || time.Since(start) != 3*leasePoll || locks != 4 ||
							strings.Count(errs.String(), "waiting for deploy lock held by ci (deploy of 2 apps, ") != lines ||
							strings.Count(errs.String(), "waiting for deploy lock held by ci (deploy of 2 apps, 1 done") != 1 {
							t.Fatalf("exit=%d requests=%v locks=%d elapsed=%v err=%q", code, requests, locks, time.Since(start), errs.String())
						}
						if scenario == "lease-progress" && !strings.Contains(errs.String(), "waiting for deploy lock held by ci (deploy of 2 apps, 2 done") {
							t.Fatalf("no line for the run's progress: %q", errs.String())
						}
					case "lease-operation":
						// Idle, then an operation, then idle again: the second idle wait prints its line again.
						if code != 0 || len(requests) != 3 || requests[0] != requests[2] || events != 1 || locks != 4 || time.Since(start) != 2*leasePoll ||
							strings.Count(errs.String(), "waiting for deploy lock held by ci (deploy of 2 apps, 1 done") != 2 ||
							strings.Count(errs.String(), "waiting for deploy lock held by ci (operation holder-op") != 1 {
							t.Fatalf("exit=%d requests=%v events=%d locks=%d elapsed=%v err=%q", code, requests, events, locks, time.Since(start), errs.String())
						}
					case "lease-json":
						var result map[string]bool
						if code != 0 || len(requests) != 2 || time.Since(start) != 3*leasePoll || errs.Len() != 0 || json.Unmarshal(out.Bytes(), &result) != nil || !result["ok"] {
							t.Fatalf("exit=%d requests=%d elapsed=%v out=%q err=%q", code, len(requests), time.Since(start), out.String(), errs.String())
						}
					case "lease-timeout":
						if code != 1 || len(requests) != 1 || time.Since(start) != 2*time.Minute || !strings.HasSuffix(errs.String(), "deploy lock still held by ci after 2m\n") {
							t.Fatalf("exit=%d requests=%d elapsed=%v err=%q", code, len(requests), time.Since(start), errs.String())
						}
					}
				case <-time.After(10 * time.Minute):
					t.Fatal("command did not finish")
				}
			})
		})
	}
}
