package tui

import (
	"io"
	"net/http"
	"testing"

	tea "charm.land/bubbletea/v2"

	"berthy/internal/api"
	"berthy/internal/strictjson"
)

func TestCompactRestartWire(t *testing.T) {
	t.Run("with role", func(t *testing.T) {
		checkCompactActionWire(t, "restart", actRestart, "web",
			`{"app":"api","dry_run":true,"request_id":"p","role":"web"}`,
			`{"app":"api","dry_run":false,"request_id":"r","role":"web"}`)
	})
	t.Run("without role", func(t *testing.T) {
		checkCompactActionWire(t, "restart", actRestart, "",
			`{"app":"api","dry_run":true,"request_id":"p"}`,
			`{"app":"api","dry_run":false,"request_id":"r"}`)
	})
}

func TestCompactRollbackWire(t *testing.T) {
	checkCompactActionWire(t, "rollback", actRollback, "",
		`{"app":"api","dry_run":true,"request_id":"p","target_release":0}`,
		`{"app":"api","dry_run":false,"request_id":"r","target_release":0}`)
}

func checkCompactActionWire(t *testing.T, path string, kind actionKind, role, preview, execute string) {
	t.Helper()
	for _, tc := range []struct {
		name, id, want string
		cmd            func(*actionOverlay) tea.Cmd
		dry            bool
	}{
		{"preview", "p", preview, (*actionOverlay).startPlan, true},
		{"execution", "r", execute, (*actionOverlay).run, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := make(chan string, 1)
			c, _ := agentServer(t, map[string]http.HandlerFunc{
				"/v1/projects/demo/environments/prod/" + path: func(w http.ResponseWriter, r *http.Request) {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					select {
					case bodies <- string(raw):
					default:
						t.Errorf("unexpected duplicate POST %s", r.URL.Path)
					}
					_, _ = w.Write([]byte(`{}`)) // The fixture already recorded the body under test.
				},
			})
			o := &actionOverlay{c: c, kind: kind, app: "api", role: role, dryID: "p", reqID: "r"}
			tc.cmd(o)().(tea.BatchMsg)[1]()
			var got string
			select {
			case got = <-bodies:
			default:
				t.Fatal("no request body captured")
			}
			if got != tc.want {
				t.Fatalf("body %q, want %q", got, tc.want)
			}
			var req api.DeployRequest
			if err := strictjson.Unmarshal([]byte(got), &req); err != nil {
				t.Fatal(err)
			}
			if req.App != "api" || req.RequestID != tc.id || req.DryRun != tc.dry || req.Role != role || req.TargetRelease != 0 {
				t.Fatalf("decoded request %+v", req)
			}
		})
	}
}
