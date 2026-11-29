package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
)

func TestCaptureReleaseReadValidation(t *testing.T) {
	const id = "op1"
	operation := releaseResponse{Status: 200, Body: []byte(`{"id":"op1","state":"failed"}`)}
	events := releaseResponse{Status: 200, ContentType: "text/event-stream; charset=utf-8", Body: []byte("event: terminal\ndata: {\"status\":\"failed\",\"operation\":{\"id\":\"op1\"}}\n\n")}
	for _, tc := range []struct {
		name       string
		op, stream releaseResponse
		want       string
	}{
		{"valid", operation, events, ""},
		{"operation forbidden", releaseResponse{Status: 403, Body: []byte(`{"code":"forbidden"}`)}, events, "operation status"},
		{"operation wrong id", releaseResponse{Status: 200, Body: []byte(`{"id":"other"}`)}, events, "operation id"},
		{"operation malformed", releaseResponse{Status: 200, Body: []byte(`{`)}, events, "operation id"},
		{"events forbidden", operation, releaseResponse{Status: 403, ContentType: "application/json", Body: []byte(`{"code":"forbidden"}`)}, "events status"},
		{"events content type", operation, releaseResponse{Status: 200, ContentType: "application/json", Body: events.Body}, "events content type"},
		{"missing terminal", operation, releaseResponse{Status: 200, ContentType: "text/event-stream", Body: []byte("id: 1\nevent: accepted\ndata: {}\n\n")}, "terminal"},
		{"wrong terminal id", operation, releaseResponse{Status: 200, ContentType: "text/event-stream", Body: []byte("event: terminal\ndata: {\"operation\":{\"id\":\"other\"}}\n\n")}, "terminal"},
		{"truncated stream", operation, releaseResponse{Status: 200, ContentType: "text/event-stream", Body: []byte("event: terminal\ndata: {\"operation\":{\"id\":\"op1\"}}\n")}, "events stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				err := validateReleaseReads(id, tc.op, tc.stream)
				if tc.want == "" {
					if err != nil {
						t.Fatalf("valid reads: %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %v, want %q", err, tc.want)
				}
			})
		})
	}
}

func TestCapturedReleaseReadsAreValid(t *testing.T) {
	_, responses := releaseLoad(t, "../api/testdata/releases/v0.8.0")
	var accepted struct {
		ID string `json:"operation_id"`
	}
	if err := json.Unmarshal(responses["agent-accepted.golden"].Body, &accepted); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if err := validateReleaseReads(accepted.ID, responses["agent-operation.golden"], responses["agent-events.golden"]); err != nil {
			t.Fatal(err)
		}
	})
}
