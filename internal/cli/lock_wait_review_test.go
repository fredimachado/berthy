package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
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
