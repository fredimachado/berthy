package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestPublicErrorWireAndCause(t *testing.T) {
	cause := errors.New("private cause")
	public := OperationFailure("public message", cause)
	if public.Status != http.StatusBadRequest || public.Code != "operation_failed" || public.Error() != "public message" {
		t.Errorf("unexpected public error: %+v", public)
	}
	wrapped := fmt.Errorf("private wrapper: %w", public)
	if !errors.Is(wrapped, cause) {
		t.Error("wrapped error lost its cause")
	}
	var found *Error
	if !errors.As(wrapped, &found) || found != public {
		t.Fatal("wrapped error lost its public error")
	}
	encoded, err := json.Marshal(found)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"code":"operation_failed","message":"public message"}`; string(encoded) != want {
		t.Errorf("JSON = %s, want %s", encoded, want)
	}
}
