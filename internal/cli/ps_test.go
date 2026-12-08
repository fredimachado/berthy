package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"kedgr/internal/api"
)

func TestPSScopesTextAndJSON(t *testing.T) {
	body := `[{"managed":true,"app_key":"api","ref":{"kind":"image","name":"api"},"roles":[{"name":"web","running":0,"desired":0,"replicas":[]},{"name":"worker","running":1,"desired":1,"replicas":[{"state":"running","health":"healthy","image":"repo:v1"}]}],"extra":{"preserve":7}},{"managed":true,"app_key":"db","docker_name":"custom-db","ref":{"kind":"compose","name":"custom-db"},"roles":[]},{"managed":true,"app_key":"adopted","docker_name":"external-svc","ref":{"kind":"image","name":"adopted"},"roles":[{"name":"main","running":0,"replicas":[]}]},{"managed":false,"docker_name":"foreign","ref":{"kind":"swarm","name":"foreign"},"roles":[]}]`
	unmanaged := false
	encoded, err := json.Marshal(api.App{Managed: &unmanaged, DockerName: "foreign", Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Roles: []api.Role{}})
	if err != nil {
		t.Fatal(err)
	}
	body = strings.TrimSuffix(body, `,{"managed":false,"docker_name":"foreign","ref":{"kind":"swarm","name":"foreign"},"roles":[]}]`) + "," + string(encoded) + "]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	cfg := ingressCLIConfig(t, srv.URL)
	run := func(flags ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		args := append([]string{"ps", "-e", "dev", "--config", cfg}, flags...)
		if code := Run(args, &out, &errs); code != 0 {
			t.Fatalf("%v: exit %d: %s", flags, code, &errs)
		}
		return out.String()
	}
	for _, tc := range []struct {
		flags []string
		all   bool
	}{{nil, false}, {[]string{"--all"}, true}} {
		text := run(tc.flags...)
		for _, want := range []string{"api", "2 services", "db", "custom-db", "external-svc", "0/0", "repo:v1"} {
			if !strings.Contains(text, want) {
				t.Errorf("%v missing %q: %s", tc.flags, want, text)
			}
		}
		if strings.Contains(text, "foreign") != tc.all {
			t.Errorf("%v foreign membership: %s", tc.flags, text)
		}
		raw := run(append(tc.flags, "--json")...)
		var got, source []map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(body), &source); err != nil {
			t.Fatal(err)
		}
		want := source[:3]
		if tc.all {
			want = source
			if !strings.Contains(raw, `"managed": false`) {
				t.Errorf("missing explicit false: %s", raw)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v JSON = %#v, want %#v", tc.flags, got, want)
		}
	}
	body = `[{"managed":false,"ref":{"kind":"swarm","name":"foreign"},"roles":[]}]`
	if got := strings.TrimSpace(run("--json")); got != "[]" {
		t.Errorf("unmanaged-only = %s, want []", got)
	}
}

func TestPSWithV080Inventory(t *testing.T) {
	body := `[{"ref":{"kind":"image","name":"old"},"roles":[{"name":"web"},{"name":"worker"}]},{"ref":{"kind":"swarm","name":"old-service"},"roles":[]},{"ref":{"kind":"compose","name":"old-project"},"roles":[]}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	cfg := ingressCLIConfig(t, srv.URL)
	for _, flags := range [][]string{nil, {"--all"}} {
		var out, errs bytes.Buffer
		args := append([]string{"ps", "-e", "dev", "--config", cfg}, flags...)
		if code := Run(args, &out, &errs); code != 0 {
			t.Errorf("%v: %d %s", flags, code, &errs)
			continue
		}
		for _, want := range []string{"old-service", "old-project", "old", "-"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%v missing %s: %s", flags, want, &out)
			}
		}
		if !regexp.MustCompile(`(?m)^old\s+image\s+web, worker\s+-\s`).MatchString(out.String()) {
			t.Errorf("legacy image name: %s", &out)
		}
		if strings.Contains(out.String(), "2 services") {
			t.Errorf("legacy image got a summary: %s", &out)
		}
		out.Reset()
		errs.Reset()
		args = append(args, "--json")
		if code := Run(args, &out, &errs); code != 0 {
			t.Fatalf("legacy JSON: %d %s", code, &errs)
		}
		var got, want []map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(body), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("legacy JSON %v, want %v", got, want)
		}
	}
}

func TestPSHelpExplainsScope(t *testing.T) {
	var out, errs bytes.Buffer
	if code := Run([]string{"ps", "--help"}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, &errs)
	}
	for _, want := range []string{"--all", "--json", "managed apps", "App is the Kedgr key for managed apps", "Docker name for unmanaged workloads", "service or Compose project", "N services", "describe"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help missing %q: %s", want, &out)
		}
	}
}

func TestPSRejectsInvalidInventory(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `[null]`, `[{"roles":{}}]`, `[`, `[] {}`} {
		var out, errs bytes.Buffer
		if code := printPS(&out, &errs, []byte(body), false, false); code != 1 || !strings.Contains(errs.String(), "invalid agent response") {
			t.Errorf("%s: %d %q", body, code, &errs)
		}
	}
}

func TestReadCommandsRejectAllOutsidePS(t *testing.T) {
	for _, rc := range readCommands {
		if rc.name == "ps" {
			continue
		}
		args := append([]string{rc.name}, rc.args...)
		args = append(args, "--all")
		var out, errs bytes.Buffer
		if code := Run(args, &out, &errs); code != 2 || !strings.Contains(errs.String(), "unknown flag --all") {
			t.Errorf("%s: %d %q", rc.name, code, &errs)
		}
	}
}

func TestPSOperationalColumns(t *testing.T) {
	body := `[{"managed":true,"app_key":"api","ref":{"kind":"image","name":"api"},"roles":[{"name":"web","desired":1,"running":0,"replicas":[{"state":"failed","health":"unknown","image":"old:v1"}]},{"name":"job","running":1,"replicas":[{"state":"running","health":"healthy","image":"live:v2"}]}],"backups":[{"name":"db","age":"3h","last_status":"failed"}]}]`
	var out, errs bytes.Buffer
	if code := printPS(&out, &errs, []byte(body), false, false); code != 0 {
		t.Fatalf("exit %d: %s", code, &errs)
	}
	for _, want := range []string{"web, job", "0/1, 1/?", "failed", "healthy", "live:v2", "db: 3h"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, &out)
		}
	}
	if strings.Contains(out.String(), "old:v1") {
		t.Errorf("stopped image shown as running: %s", &out)
	}
}

// TestPSShowsServersOnlyWhenThereAreSeveral checks that the Servers column appears only when the shown replicas run on more
// than one server. A replica without a server, such as a pending task, does not count, and only the shown apps count.
func TestPSShowsServersOnlyWhenThereAreSeveral(t *testing.T) {
	managed, unmanaged := true, false
	app := func(name string, isManaged *bool, servers ...string) api.App {
		role := api.Role{Name: "main", Replicas: []api.Replica{}}
		for _, server := range servers {
			role.Replicas = append(role.Replicas, api.Replica{State: "running", Server: server})
		}
		return api.App{Ref: api.AppRef{Kind: "image", Name: name}, Managed: isManaged, AppKey: name, Roles: []api.Role{role}}
	}
	for _, tc := range []struct {
		name    string
		apps    []api.App
		all     bool
		servers string // the Servers cell of the first row, or "" when the column must not appear
	}{
		{"one server", []api.App{app("api", &managed, "desktop", "desktop"), app("web", &managed, "desktop")}, false, ""},
		{"one server and a pending task", []api.App{app("api", &managed, "desktop", "")}, false, ""},
		{"two servers in one app", []api.App{app("api", &managed, "worker-1", "desktop", "")}, false, "desktop, worker-1"},
		{"two servers across apps", []api.App{app("api", &managed, "desktop"), app("web", &managed, "worker-1")}, false, "desktop"},
		{"the other server only in a hidden app", []api.App{app("api", &managed, "desktop"), app("other", &unmanaged, "worker-1")}, false, ""},
		{"the other server in a shown app", []api.App{app("api", &managed), app("other", &unmanaged, "desktop", "worker-1")}, true, "-"},
		{"a server name with terminal control", []api.App{app("api", &managed, "evil\x1b[2J", "desktop")}, false, "desktop, evil"},
	} {
		body, err := json.Marshal(tc.apps)
		if err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if code := printPS(&out, &errs, body, false, tc.all); code != 0 {
			t.Fatalf("%s: exit %d: %s", tc.name, code, &errs)
		}
		lines := strings.Split(out.String(), "\n")
		header := strings.Fields(lines[0])
		column := slices.Index(header, "Servers")
		if tc.servers == "" {
			if column >= 0 {
				t.Errorf("%s: Servers column shown:\n%s", tc.name, &out)
			}
			continue
		}
		if column < 0 || header[column-1] != "Replicas" {
			t.Errorf("%s: want Servers after Replicas:\n%s", tc.name, &out)
			continue
		}
		if !strings.Contains(lines[1], tc.servers) || strings.Contains(out.String(), "\x1b") {
			t.Errorf("%s: first row %q, want the servers %q and no escape", tc.name, lines[1], tc.servers)
		}
	}
}

func TestPSRejectsInventoryWithoutReference(t *testing.T) {
	for _, body := range []string{`[{"error":"inventory unavailable"}]`, `[{"managed":false,"ref":{"kind":"swarm"}}]`, `[{"ref":{"name":"missing-kind"}}]`, `[{"ref":{"kind":"image","name":"valid"}},{"managed":false}]`} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
			defer srv.Close()
			cfg := ingressCLIConfig(t, srv.URL)
			for _, flags := range [][]string{nil, {"--json"}} {
				var out, errs bytes.Buffer
				args := append([]string{"ps", "-e", "dev", "--config", cfg}, flags...)
				if code := Run(args, &out, &errs); code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), "invalid agent response") {
					t.Errorf("%v: exit %d stdout %q stderr %q", flags, code, &out, &errs)
				}
			}
		})
	}
}

func TestPSWithAMissingConfigSaysNoContextYet(t *testing.T) {
	isolatedUserConfig(t)
	missing := filepath.Join(t.TempDir(), "missing.json")
	t.Setenv("KEDGR_CONFIG", missing)
	code, out, errs := runCLI("ps", "-e", "prod", "--project", "notes")
	want := "no context for notes/prod in " + missing + ": kedgr setup writes one, or add it with kedgr context add\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPSWithAnUnreadableConfigKeepsCannotRead(t *testing.T) {
	isolatedUserConfig(t)
	// A directory at the configuration path exists but cannot be read as the file.
	dir := t.TempDir()
	t.Setenv("KEDGR_CONFIG", dir)
	code, out, errs := runCLI("ps", "-e", "prod", "--project", "notes")
	want := "cannot read config " + dir + "\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPSWithAMissingConfigEscapesThePath(t *testing.T) {
	isolatedUserConfig(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing\n\x1b[31m.json")
	if _, err := os.ReadFile(missing); err == nil || !errors.Is(err, fs.ErrNotExist) {
		t.Skip("OS refuses this file name as invalid rather than missing")
	}
	t.Setenv("KEDGR_CONFIG", missing)
	code, out, errs := runCLI("ps", "-e", "prod", "--project", "notes")
	want := "no context for notes/prod in " + filepath.Join(dir, "missing") + ` \x1b[31m.json` + ": kedgr setup writes one, or add it with kedgr context add\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPSWithAMissingConfigNamesTheManifestProject(t *testing.T) {
	isolatedUserConfig(t)
	missing := filepath.Join(t.TempDir(), "missing.json")
	t.Setenv("KEDGR_CONFIG", missing)
	manifestDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(manifestDir, "kedgr.yml"), []byte("project: notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(manifestDir)
	code, out, errs := runCLI("ps", "-e", "prod")
	want := "no context for notes/prod in " + missing + ": kedgr setup writes one, or add it with kedgr context add\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPSWithAMissingConfigIgnoresABadManifest(t *testing.T) {
	isolatedUserConfig(t)
	missing := filepath.Join(t.TempDir(), "missing.json")
	t.Setenv("KEDGR_CONFIG", missing)
	manifestDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(manifestDir, "kedgr.yml"), []byte("network: demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(manifestDir)
	code, out, errs := runCLI("ps", "-e", "prod")
	want := "no context for prod in " + missing + ": kedgr setup writes one, or add it with kedgr context add\n"
	if code != 1 || out != "" || errs != want || strings.Contains(errs, "cannot read the project") {
		t.Fatalf("exit %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPSRefusesATokenWithALineBreak(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	cfg := ingressCLIConfig(t, srv.URL)
	t.Setenv("KEDGR_TEST_TOKEN", "")
	var missingOut, missingErr bytes.Buffer
	missingCode := Run([]string{"ps", "-e", "dev", "--config", cfg}, &missingOut, &missingErr)
	if missingCode == 0 || calls.Load() != 0 {
		t.Fatalf("missing token: exit %d calls %d", missingCode, calls.Load())
	}
	t.Setenv("KEDGR_TEST_TOKEN", "tok\r")
	var out, errs bytes.Buffer
	code := Run([]string{"ps", "-e", "dev", "--config", cfg}, &out, &errs)
	want := "KEDGR_TEST_TOKEN holds a line break: remove it\n"
	if code != missingCode || out.Len() != 0 || errs.String() != want || calls.Load() != 0 {
		t.Fatalf("exit %d (want %d) calls %d stdout %q stderr %q", code, missingCode, calls.Load(), out.String(), errs.String())
	}
}
