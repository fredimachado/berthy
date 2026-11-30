package agent

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/api"
)

func TestPlanResponseWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	body := deployBodyWith(t, true)
	check := func(path, want string) {
		t.Helper()
		w := f.call("POST", path, apDeployToken, body)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s: %d %q want %q", path, w.Code, w.Body.String(), want)
		}
	}
	prefix := `{"app":"api","image":"ghcr.io/acme/api@` + apDigest + `","roles":["web"]`
	check("/deploys", prefix+`,"diff":{"new":true}}`+"\n")
	first, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-field-first.golden"))
	if err != nil {
		t.Fatal(err)
	}
	check(fieldPreviewPath, string(first))
	baseID := recordPreviewRelease(t, f.s, "first", []byte(apManifestSource))
	changed, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-field-changed.golden"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(changed), `"base":1`, `"base":`+fmt.Sprint(baseID), 1)
	check(fieldPreviewPath, want)
	recordPreviewRelease(t, f.s, "second", previewManifest(t, []byte(body)))
	history := f.call("GET", "/history/api/diff?release=2", apReadToken, "")
	historyWant, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-history.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if history.Code != 200 || history.Body.String() != string(historyWant) {
		t.Fatalf("history: %d %q want %q", history.Code, history.Body.String(), historyWant)
	}
}

func TestRestoreResponseWire(t *testing.T) {
	rows := gateRows(t, false)
	row := rows["restore"]
	for _, tc := range []struct {
		name, fixture string
		command       bool
	}{{"volume", "restore-volume.json", false}, {"command", "restore-command.json", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := row.fixture(t)
			row.setup(f)
			if tc.command {
				f.ctrl.Restorer = commandPlanRestorer{f.ctrl.Restorer}
			}
			b, err := os.ReadFile(filepath.Join("..", "api", "testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			w := f.call("POST", "/restore", apAdminToken, string(b))
			want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-restore-"+tc.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || w.Body.String() != string(want) {
				t.Fatalf("restore: %d %q want %q", w.Code, w.Body.String(), want)
			}
		})
	}
}

func TestApplyResponseWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	body, err := os.ReadFile(filepath.Join("..", "api", "testdata", "apply-request.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := f.call("POST", "/apply", apDeployToken, string(body))
	want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-apply.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || w.Body.String() != string(want) {
		t.Fatalf("apply: %d %q want %q", w.Code, w.Body.String(), want)
	}
}

func TestPlanSharedContracts(t *testing.T) {
	var _ func(*routeRuntime, routeCall, readRouteBody[api.RestoreRequest]) = (*routeRuntime).handleRestore //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(*routeRuntime, routeCall, readRouteBody[api.ApplyRequest]) = (*routeRuntime).handleApply     //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(http.ResponseWriter, api.DeployPlan) = writeDeployFieldPreview                               //nolint:staticcheck // The explicit signature checks the wire contract.
	_ = api.ApplyResult{}
	_ = api.DeployFieldPreview{DeployPlan: api.DeployPlan{}, ReleaseDiff: api.ReleaseDiff{Fields: []api.DiffField{}}}
}
