package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/logs"
	"kedgr/internal/state"
)

// TestManagedLogSecretsRedactAFilledTemplate: the filled value of a template variable is redacted from the logs of its
// containers as a whole, and so is the secret it was built from, rotated or not.
func TestManagedLogSecretsRedactAFilledTemplate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	s, err := state.OpenForTest(dir, key, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "r", ActorID: "a", Kind: "deploy", App: "api", PublicRequest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	m := []byte(`{"project":"demo","network":"demo","apps":{"api":{"kind":"image","image":"alpine","roles":{"web":{}},"env":{"template":{"DATABASE_URL":"postgres://u:${DB_PW}@db/x"}}}}}`)
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "api", Manifest: m, Bindings: []state.Binding{{App: "api", Role: "web", Name: "demo-api-web", ServiceID: "service1"}}}}); err != nil {
		t.Fatal(err)
	}
	if err = s.PutSecret(ctx, state.Actor{ID: "admin"}, state.SecretInfo{Name: "DB_PW"}, []byte("new-pw")); err != nil {
		t.Fatal(err)
	}
	d := &deploy.Controller{Store: s}
	app := api.App{Ref: api.AppRef{Kind: "swarm", Name: "demo-api-web"}}
	// The container still runs the value of the password before the rotation.
	source := fakeManagedLogs{service: engine.ServiceSnapshot{ID: "service1", Spec: []byte(`{}`)}, env: []string{"DATABASE_URL=postgres://u:old-pw@db/x"}}
	secret, err := managedLogSecrets(ctx, d, source, source, app, []logs.Identity{{ContainerID: "c1"}})
	if err != nil {
		t.Fatal(err)
	}
	redacted := redactRecords([]logs.Record{{Message: "dsn postgres://u:old-pw@db/x and new-pw"}}, secret, nil)
	if got, want := redacted[0].Message, "dsn [REDACTED] and [REDACTED]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if strings.Contains(redacted[0].Message, "pw") {
		t.Fatalf("a value leaked: %q", redacted[0].Message)
	}
}
