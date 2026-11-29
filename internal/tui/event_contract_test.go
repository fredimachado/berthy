package tui

import "testing"

func TestEventReaderUsesRolloutAndStepContracts(t *testing.T) {
	for _, tc := range []struct{ kind, body, want string }{
		{"rollout", `{"role":"web","status":"ready"}`, "rollout web"},
		{"step", `{"step":"removed service"}`, "removed service"},
		{"verify", `{"check":"network","role":"web","status":"ok","step":"ready"}`, "ready"},
		{"old_event", `{"message":"old text"}`, "old text"},
		{"future_event", `{"name":"worker"}`, "future event worker"},
	} {
		if got := eventText(tc.kind, tc.body); got != tc.want {
			t.Errorf("%s: %q want %q", tc.kind, got, tc.want)
		}
	}
}
