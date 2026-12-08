package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/api"
)

var updateGolden = flag.Bool("update", false, "rewrite CLI output golden files")

func checkGolden(t *testing.T, path, got string, update bool) {
	t.Helper()
	got = strings.ReplaceAll(got, "\r\n", "\n")
	if update {
		if err := os.WriteFile(path, []byte(got), 0644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	want := strings.ReplaceAll(string(data), "\r\n", "\n")
	if want == got {
		return
	}
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wantLines) || i < len(gotLines); i++ {
		if i >= len(wantLines) {
			t.Errorf("%s:%d: unexpected line %q", path, i+1, gotLines[i])
			return
		}
		if i >= len(gotLines) {
			t.Errorf("%s:%d: missing line %q", path, i+1, wantLines[i])
			return
		}
		if wantLines[i] != gotLines[i] {
			t.Errorf("%s:%d: got %q, want %q", path, i+1, gotLines[i], wantLines[i])
			return
		}
	}
}

func TestGoldenLineEndingsAndUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.golden")
	if err := os.WriteFile(path, []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, path, "first \r\nsecond\r\n", true)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "first \nsecond\n" {
		t.Errorf("updated fixture = %q, want %q", got, "first \nsecond\n")
	}
	checkGolden(t, path, strings.ReplaceAll(string(got), "\n", "\r\n"), false)
}

func TestCLIOutput(t *testing.T) {
	cases := map[string]func(*testing.T) string{
		"setup-summary.golden":          goldenSetup,
		"doctor.golden":                 goldenDoctor,
		"held-deploy.golden":            goldenHeldDeploy,
		"skill-install.golden":          func(t *testing.T) string { return goldenSkillInstall(t, false) },
		"skill-install-refusal.golden":  func(t *testing.T) string { return goldenSkillInstall(t, true) },
		"compose-version.golden":        func(t *testing.T) string { return goldenVersionRefusal(t, true) },
		"image-version-required.golden": func(t *testing.T) string { return goldenVersionRefusal(t, false) },
		"server-list.golden":            goldenServerList,
		"help.golden": func(t *testing.T) string {
			t.Setenv("KEDGR_ENV", "dev")
			t.Setenv("KEDGR_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
			code, out, errs := runCLI("--help")
			if code != 0 || errs != "" {
				t.Fatalf("--help exit %d, stderr %q", code, errs)
			}
			return out
		},
		"help-deploy.golden": func(t *testing.T) string {
			t.Setenv("KEDGR_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
			code, out, errs := runCLI("help", "deploy")
			if code != 0 || errs != "" {
				t.Fatalf("help deploy exit %d, stderr %q", code, errs)
			}
			return out
		},
		"backup-list.golden": func(t *testing.T) string {
			var out, errs bytes.Buffer
			if code := printBackups(&out, &errs, []byte(backupEntries), false); code != 0 || errs.Len() != 0 {
				t.Fatalf("backup list exit %d, stderr %q", code, errs.String())
			}
			return out.String()
		},
		"backup-run.golden": func(t *testing.T) string {
			code, out, errs := runBackup(t, &backupAgent{finishAt: 1, final: changedBackup})
			if code != 0 || errs != "" {
				t.Fatalf("backup run exit %d, stderr %q", code, errs)
			}
			return out
		},
		"ps.golden": func(t *testing.T) string {
			t.Setenv("NO_COLOR", "1")
			zero := uint64(0)
			managed := true
			apps := []api.App{{Ref: api.AppRef{Kind: "image", Name: "web"}, Managed: &managed, AppKey: "web", DockerName: "demo-dev-web-main", Roles: []api.Role{{Name: "main", Desired: &zero, Replicas: []api.Replica{}}}}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/environments/dev/apps" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewEncoder(w).Encode(apps); err != nil {
					t.Errorf("encode apps: %v", err)
				}
			}))
			defer server.Close()
			code, out, errs := runCLI("ps", "-e", "dev", "--config", ingressCLIConfig(t, server.URL))
			if code != 0 || errs != "" {
				t.Fatalf("ps exit %d, stderr %q", code, errs)
			}
			return out
		},
	}
	guide, err := os.ReadFile("../../docs/user-guide.md")
	if err != nil {
		t.Fatal(err)
	}
	samples, err := readGuideSamples(string(guide))
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string][]guideSample)
	for _, sample := range samples {
		if _, ok := cases[sample.name]; !ok {
			t.Errorf("docs/user-guide.md:%d: unknown golden %s", sample.line-2, sample.name)
			continue
		}
		byName[sample.name] = append(byName[sample.name], sample)
	}
	for name, capture := range cases {
		t.Run(strings.TrimSuffix(name, ".golden"), func(t *testing.T) {
			got := capture(t)
			t.Run("golden", func(t *testing.T) { checkGolden(t, filepath.Join("testdata", name), got, *updateGolden) })
			t.Run("guide", func(t *testing.T) {
				if len(byName[name]) == 0 {
					t.Errorf("docs/user-guide.md: no sample for %s", name)
				}
				for _, sample := range byName[name] {
					checkGuideSample(t, sample, got)
				}
			})
		})
	}
}
