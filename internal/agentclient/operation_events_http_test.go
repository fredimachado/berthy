package agentclient

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
)

func TestReadOperationEventsResumesAfterCutFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const first = "id: 1\nevent: accepted\ndata: {}\n\n"
		const second = "id: 2\nevent: step\ndata: {\"step\":\"ready\"}\n\n"
		const terminal = "event: terminal\ndata: {\"status\":\"succeeded\"}\n\n"
		const wire = "/base/v1/projects/demo/environments/lab/operations/op%2Fa%252Fb%20%3F/events"
		base, _ := url.Parse("http://agent.invalid/base?unrelated=1")
		target := &Target{Base: base, Prefix: "/base/v1/projects/demo/environments/lab/", Token: "test-token"}
		attempts, closed := 0, 0
		client := &http.Client{Transport: operationTestTransport(func(r *http.Request) (*http.Response, error) {
			attempts++
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("expected an authorized GET")
			}
			body, uri, after := first+second[:len(second)-1], wire+"?progress=1", ""
			if attempts == 2 {
				body, uri, after = first+second+terminal, wire, "1"
			}
			if r.URL.RequestURI() != uri || r.Header.Get("Last-Event-ID") != after || (after == "" && len(r.Header.Values("Last-Event-ID")) != 0) {
				t.Errorf("URI=%q cursor=%q", r.URL.RequestURI(), r.Header.Get("Last-Event-ID"))
			}
			return &http.Response{StatusCode: 200, Body: operationEventTestBody{strings.NewReader(body), func() { closed++ }}}, nil
		})}
		var got []OperationEvent
		accept := func(event OperationEvent) error { got = append(got, event); return nil }
		id := "op/a%2Fb ?"
		last, result, err := ReadOperationEvents(t.Context(), client, target, id, OperationEventOptions{Progress: true}, accept)
		if last != 1 || result.Status != 200 || !errors.Is(err, io.ErrUnexpectedEOF) || len(got) != 1 || attempts != 1 || closed != 1 {
			t.Fatalf("first read: cursor=%d status=%d err=%v callbacks=%d requests=%d closed=%d", last, result.Status, err, len(got), attempts, closed)
		}
		last, result, err = ReadOperationEvents(t.Context(), client, target, id, OperationEventOptions{After: last}, accept)
		want := []OperationEvent{
			{ID: 1, Kind: "accepted", Data: []byte(`{}`)},
			{ID: 2, Kind: "step", Data: []byte(`{"step":"ready"}`)},
			{Kind: "terminal", Data: []byte(`{"status":"succeeded"}`)},
		}
		if last != 2 || result.Status != 200 || err != nil || attempts != 2 || closed != 2 || !reflect.DeepEqual(got, want) {
			t.Fatalf("replay: cursor=%d status=%d err=%v events=%+v requests=%d closed=%d", last, result.Status, err, got, attempts, closed)
		}
	})
}

type operationEventTestBody struct {
	io.Reader
	close func()
}

func (b operationEventTestBody) Close() error { b.close(); return nil }

func TestReadOperationEventsReturnsRefusal(t *testing.T) {
	const diagnostic = `{"message":"denied"}`
	for _, tc := range []struct {
		name string
		body io.Reader
		data string
	}{
		{"complete", strings.NewReader(diagnostic), diagnostic},
		{"cut", io.MultiReader(strings.NewReader(diagnostic), failedOperationBody{}), ""},
		{"oversized", strings.NewReader(strings.Repeat("x", (1<<20)+1)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := url.Parse("http://agent.invalid")
			target := &Target{Base: base, Prefix: "/v1/projects/demo/environments/lab/"}
			closed := false
			client := &http.Client{Transport: operationTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 403, Body: operationEventTestBody{tc.body, func() { closed = true }}}, nil
			})}
			last, result, err := ReadOperationEvents(t.Context(), client, target, "op", OperationEventOptions{After: 7}, func(OperationEvent) error {
				t.Error("refusal delivered a callback")
				return nil
			})
			if last != 7 || result.Status != 403 || string(result.Data) != tc.data || err != nil || !closed {
				t.Fatalf("cursor=%d status=%d bytes=%d err=%v closed=%t", last, result.Status, len(result.Data), err, closed)
			}
		})
	}
}

func TestReadOperationEventsSnapshot(t *testing.T) {
	const frame = "id: 8\nevent: verify\ndata: {}\n\n"
	for _, tc := range []struct {
		name     string
		body     io.Reader
		wantLast uint64
		wantErr  error
	}{
		{"read failure discards frames", io.MultiReader(strings.NewReader(frame), failedOperationBody{}), 7, io.ErrUnexpectedEOF},
		{"oversized body discards frames", strings.NewReader(frame + strings.Repeat(" ", 1<<20)), 7, ErrInvalidResponse},
		{"truncated frame keeps complete frames", strings.NewReader(frame + "id: 9\n"), 8, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := url.Parse("http://agent.invalid")
			target := &Target{Base: base, Prefix: "/v1/projects/demo/environments/lab/"}
			client := &http.Client{Transport: operationTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(tc.body)}, nil
			})}
			seen := uint64(7)
			last, result, err := ReadOperationEvents(t.Context(), client, target, "op", OperationEventOptions{After: 7, Snapshot: true}, func(event OperationEvent) error {
				if seen != 7 || event.ID != 8 || event.Kind != "verify" {
					t.Errorf("unexpected callback: %+v", event)
				}
				seen = event.ID
				return nil
			})
			if last != tc.wantLast || seen != tc.wantLast || result.Status != 200 || !errors.Is(err, tc.wantErr) {
				t.Fatalf("cursor=%d seen=%d status=%d err=%v", last, seen, result.Status, err)
			}
		})
	}
}

func TestReadOperationEventsStopsOnCallback(t *testing.T) {
	base, _ := url.Parse("http://agent.invalid")
	target := &Target{Base: base, Prefix: "/v1/projects/demo/environments/lab/"}
	closed := false
	client := &http.Client{Transport: operationTestTransport(func(*http.Request) (*http.Response, error) {
		frame := strings.NewReader("id: 8\nevent: step\ndata: {}\n\n")
		body := io.MultiReader(frame, failedOperationBody{})
		return &http.Response{StatusCode: 200, Body: operationEventTestBody{body, func() { closed = true }}}, nil
	})}
	calls := 0
	last, result, err := ReadOperationEvents(t.Context(), client, target, "op", OperationEventOptions{After: 7}, func(event OperationEvent) error {
		calls++
		if event.ID != 8 {
			t.Errorf("event=%+v", event)
		}
		return ErrStopEvents
	})
	if last != 8 || result.Status != 200 || err != nil || calls != 1 || !closed {
		t.Fatalf("cursor=%d status=%d err=%v callbacks=%d closed=%t", last, result.Status, err, calls, closed)
	}
}
