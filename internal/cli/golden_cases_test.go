package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
	"kedgr/internal/setup"
)

func goldenSkillInstall(t *testing.T, refuse bool) string {
	relative := filepath.Join(".agents", "skills")
	dir := filepath.Join(t.TempDir(), relative)
	path := filepath.Join(dir, "kedgr", "SKILL.md")
	wantCode := 0
	if refuse {
		wantCode = 1
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# My skill\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errs := runCLI("skill", "install", "--dir", dir)
	if code != wantCode || (refuse && out != "") || (!refuse && errs != "") {
		t.Fatalf("skill install exit %d, stdout %q, stderr %q", code, out, errs)
	}
	return strings.ReplaceAll(out+errs, path, filepath.ToSlash(filepath.Join(relative, "kedgr", "SKILL.md")))
}

func goldenSetup(t *testing.T) string {
	t.Setenv("NO_COLOR", "1")
	old := hiddenInput
	hiddenInput = func() (func(context.Context) ([]byte, error), bool) { return nil, false }
	t.Cleanup(func() { hiddenInput = old })
	f := setupFlags{env: "prod"}
	from := setupFrom{project: "todo", manifest: &manifest.Manifest{}, ingress: true}
	report := setupReport{Project: "todo", Environment: "prod", Target: "ops@192.168.50.5", OK: true}
	session := &setup.Session{KeyCopyPath: "/home/me/.kedgr/keys/kedgr.todo.prod.91c0aa11bb22cc33.key", Token: "<token>", TokenLive: true, TokenEnv: "KEDGR_TODO_PROD_TOKEN"}
	var out, errs bytes.Buffer
	code := writeSetupReport(context.Background(), f, from, report, session, &out, &errs)
	if code != 0 || errs.Len() != 0 {
		t.Fatalf("setup report exit %d, stderr %q", code, errs.String())
	}
	return out.String()
}

func goldenSetupServers(t *testing.T) string {
	t.Setenv("NO_COLOR", "1")
	dir := t.TempDir()
	base := "project: todo\nnetwork: todo-prod\napps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web: {}\n"
	overlay := "servers:\n  pg:\n    ssh: ops@192.168.50.5\n    address: 192.168.50.5\n    agent: true\n    labels:\n      tier: db\n  api1:\n    ssh: ops@192.168.50.6\n    address: 192.168.50.6\n"
	if err := os.WriteFile(filepath.Join(dir, "kedgr.yml"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kedgr.prod.yml"), []byte(overlay), 0o600); err != nil {
		t.Fatal(err)
	}
	pg := installedServer(t, "ops@192.168.50.5")
	pg.probe = strings.ReplaceAll(pg.probe, "172.31.250.10", "192.168.50.5")
	pg.config = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(pg.config, "172.31.250.10", "192.168.50.5"), "p5net", "todo-prod"), `"shop"`, `"todo"`), `"p5"`, `"prod"`)
	api1 := installedServer(t, "ops@192.168.50.6")
	api1.probe = strings.ReplaceAll(api1.probe, "172.31.250.10", "192.168.50.6")
	api1.probe = strings.ReplaceAll(api1.probe, "swarm=active true", "swarm=active false")
	api1.nodeInstalled = true
	api1.nodeConfig = fmt.Sprintf(`{"listen":"192.168.50.6:7711","docker_socket":"/var/run/docker.sock","token_digest":%q}`+"\n", testNodeDigest)
	withMultiSetupRunners(t, map[string]*setupServer{"ops@192.168.50.5": pg, "ops@192.168.50.6": api1})
	t.Setenv("KEDGR_TODO_PROD_TOKEN", testNodeAdminTok)
	code, out, errs := runSetupCmd("-e", "prod", "--manifest-dir", dir)
	if code != 0 || errs != "" {
		t.Fatalf("setup servers exit %d, stderr %q\n%s", code, errs, out)
	}
	return strings.ReplaceAll(out, shellWord(dir), "<dir>")
}

func goldenDoctor(t *testing.T) string {
	t.Setenv("NO_COLOR", "1")
	stampCLI(t, "v1.0.0")
	old := KeyHome
	home := t.TempDir()
	KeyHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { KeyHome = old })
	report := api.DoctorReport{KeyID: "3f2a9c01e4b7d210", Checks: []api.Check{{Name: "agent", OK: true, Critical: true, Detail: "v1.0.0"}, {Name: "host", OK: false, Critical: false, Detail: "server"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(report); err != nil {
			t.Errorf("encode doctor report: %v", err)
		}
	}))
	defer server.Close()
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`{"projects":{"todo":{"environments":{"prod":{"url":%q,"token_env":"KEDGR_TEST_TOKEN"}}}}}`, server.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEDGR_TEST_TOKEN", "test-token")
	code, out, errs := runCLI("doctor", "-e", "prod", "--config", cfg)
	if code != 0 || errs != "" {
		t.Fatalf("doctor exit %d, stderr %q", code, errs)
	}
	return out
}

func goldenHeldDeploy(t *testing.T) string {
	t.Setenv("NO_COLOR", "1")
	held := `{"approval_id":"5f1c0d2a1234567890abcdef12345678","expires":"2026-11-16T12:15:00Z","plan":` + diffPlanBody + `}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerCapablePolicy(w, r) {
			return
		}
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/deploys") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Kedgr-Approval", "pending")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, held)
	}))
	defer server.Close()
	code, out, errs := runCLI("deploy", "api", "-e", "dev", "--config", ingressCLIConfig(t, server.URL), "--manifest-dir", apiManifestDir(t), "--version", "sha256:"+strings.Repeat("a", 64))
	if code != exitHeld || errs != "" {
		t.Fatalf("held deploy exit %d, stdout %q, stderr %q", code, out, errs)
	}
	return out
}

func goldenVersionRefusal(t *testing.T, compose bool) string {
	t.Setenv("NO_COLOR", "1")
	var bodies []map[string]any
	cfg := composeAgent(t, &bodies)
	var args []string
	if compose {
		dir := writeComposeProject(t, composeManifest, "services: {}\n")
		args = []string{"deploy", "db", "-e", "dev", "--config", cfg, "--manifest-dir", dir, "--version", "v1"}
	} else {
		args = []string{"deploy", "api", "-e", "dev", "--config", cfg, "--manifest-dir", apiManifestDir(t), "--dry-run"}
	}
	code, out, errs := runCLI(args...)
	if code != 2 || out != "" || len(bodies) != 0 {
		t.Fatalf("refusal exit %d, stdout %q, stderr %q, requests %v", code, out, errs, bodies)
	}
	return errs
}
