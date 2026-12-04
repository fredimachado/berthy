package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"berthy/internal/manifest"
)

const validateBase = `project: demo
network: demo
apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    roles:
      web:
        port: 70000
destinations:
  s3:
    type: s3
    bucket: my-bucket
    endpoint: https://s3.example.com
    access_key_secret: AK
    secret_key_secret: SK
backups:
  data:
    app: api
    volume: data
    destination: s3
`

func validateDir(t *testing.T, base, overlay string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "berthy.yml"), []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	if overlay != "" {
		if err := os.WriteFile(filepath.Join(dir, "berthy.prod.yml"), []byte(overlay), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestConfigValidateReportsEveryProblemWithItsPlace(t *testing.T) {
	dir := validateDir(t, validateBase, "backups:\n  data:\n    destination: nope\n")
	var out, errs bytes.Buffer
	code := Run([]string{"config", "validate", "-e", "prod", "--manifest-dir", dir}, &out, &errs)
	want := "berthy.yml:9:9: apps.api.roles.web.port: app api role web: invalid settings\n" +
		"berthy.prod.yml:3:5: backups.data.destination: backup data: unknown destination\n" +
		"2 problems\n"
	if code != 1 || out.Len() != 0 || errs.String() != want {
		t.Fatalf("exit %d\nstdout %q\nstderr %q\nwant stderr %q", code, out.String(), errs.String(), want)
	}
}

func TestConfigValidateCountsOneProblem(t *testing.T) {
	dir := validateDir(t, validateBase, "")
	var out, errs bytes.Buffer
	code := Run([]string{"config", "validate", "-e", "dev", "--manifest-dir", dir}, &out, &errs)
	if code != 1 || !strings.HasSuffix(errs.String(), "\n1 problem\n") {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
}

func TestConfigValidateComposeFile(t *testing.T) {
	const base = `project: demo
network: demo
apps:
  postgres:
    kind: compose
    file: deploy/postgres.yml
`
	for _, tc := range []struct {
		name, content, problem string
	}{
		{name: "missing", problem: "compose file not found"},
		{name: "invalid YAML", content: "services: [\n  bad: : yaml\n", problem: "compose file is not valid YAML"},
		{name: "outside", content: "services: {}\n", problem: "compose file must be inside the manifest directory"},
		{name: "directory", problem: "compose file unavailable"},
		{name: "oversized", content: strings.Repeat("#", manifest.MaxComposeFile+1), problem: "compose file exceeds 512 KiB"},
		{name: "not sendable", content: "services:\x00\n", problem: manifest.ErrComposeFile.Error()},
		{name: "valid", content: "x-db: &db\n  image: postgres:16\nservices:\n  postgres:\n    <<: *db\n" + validateComposeNetwork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := validateDir(t, base, "")
			t.Setenv("BERTHY_CONFIG", filepath.Join(dir, "config.json"))
			file := filepath.Join(dir, "deploy", "postgres.yml")
			if err := os.Mkdir(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "missing":
			case "directory":
				if err := os.Mkdir(file, 0700); err != nil {
					t.Fatal(err)
				}
			case "outside":
				outside := filepath.Join(t.TempDir(), "postgres.yml")
				if err := os.WriteFile(outside, []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, file); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("cannot create a symlink on Windows: %v", err)
					}
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(file, []byte(tc.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, errs bytes.Buffer
			args := []string{"config", "validate", "-e", "prod", "--manifest-dir", dir}
			code := Run(args, &out, &errs)
			if tc.problem != "" {
				want := "berthy.yml:6:5: apps.postgres.file: " + tc.problem + ": deploy/postgres.yml\n1 problem\n"
				if tc.name == "invalid YAML" {
					want = "berthy.yml:6:5: apps.postgres.file: " + tc.problem + ": deploy/postgres.yml:1\n1 problem\n"
				}
				if code != 1 || out.Len() != 0 || errs.String() != want {
					t.Errorf("exit %d, stdout %q, stderr %q, want stderr %q", code, out.String(), errs.String(), want)
				}
				out.Reset()
				errs.Reset()
				if code := Run(append(args, "--json"), &out, &errs); code != 1 || out.Len() != 0 || errs.String() != want {
					t.Errorf("JSON exit %d, stdout %q, stderr %q, want stderr %q", code, out.String(), errs.String(), want)
				}
				return
			}
			if code != 0 || out.String() != "manifest valid\n" || errs.Len() != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errs.String())
			}
			out.Reset()
			if code := Run(append(args, "--json"), &out, &errs); code != 0 || out.String() != "{\n  \"warnings\": []\n}\n" || errs.Len() != 0 {
				t.Fatalf("JSON exit %d, stdout %q, stderr %q", code, out.String(), errs.String())
			}
		})
	}
}

func TestConfigValidateMalformedComposeUsesOverlayOrigin(t *testing.T) {
	dir := validateDir(t, composeManifest, "apps:\n  db:\n    file: malformed.yml\n")
	t.Setenv("BERTHY_CONFIG", filepath.Join(dir, "config.json"))
	if err := os.WriteFile(filepath.Join(dir, "malformed.yml"), []byte("services: [\n  bad: : yaml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("config", "validate", "-e", "prod", "--manifest-dir", dir)
	want := "berthy.prod.yml:3:5: apps.db.file: compose file is not valid YAML: malformed.yml:1\n1 problem\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, want)
	}
}

func TestConfigValidateComposeFileUsesOverlayOrigin(t *testing.T) {
	const base = "project: demo\nnetwork: demo\napps:\n  postgres:\n    kind: compose\n    file: compose.yml\n"
	dir := validateDir(t, base, "apps:\n  postgres:\n    file: deploy/missing.yml\n")
	t.Setenv("BERTHY_CONFIG", filepath.Join(dir, "config.json"))
	code, out, errs := runCLI("config", "validate", "-e", "prod", "--manifest-dir", dir)
	want := "berthy.prod.yml:3:5: apps.postgres.file: compose file not found: deploy/missing.yml\n1 problem\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, want)
	}
}

func TestConfigShowStillPrintsOneLine(t *testing.T) {
	dir := validateDir(t, validateBase, "backups:\n  data:\n    destination: nope\n")
	var out, errs bytes.Buffer
	code := Run([]string{"config", "show", "-e", "prod", "--manifest-dir", dir}, &out, &errs)
	if code != 1 || errs.String() != "app api role web: invalid settings\n" {
		t.Fatalf("exit %d, stderr %q", code, errs.String())
	}
}

// longPairManifest has a project that, with a 30-character environment, makes <project>-<environment> one character too long.
var longPairManifest = "project: " + strings.Repeat("p", 30) + "\nnetwork: demo\napps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web: {}\n"

const longPairMessage = "<project>-<environment> is longer than 59 characters; shorten the project or environment"

func TestConfigValidateRefusesAPairOverTheLengthBound(t *testing.T) {
	env := strings.Repeat("e", 30)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "berthy.yml"), []byte(longPairManifest), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code := Run([]string{"config", "validate", "-e", env, "--manifest-dir", dir}, &out, &errs)
	if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), longPairMessage) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errs.String())
	}
}
