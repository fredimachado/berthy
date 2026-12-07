package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"kedgr/internal/keycopy"
	"kedgr/internal/scope"
)

const usage = "usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]\n"

var fakeBin string

func TestMain(m *testing.M) {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "bw" {
		os.Exit(fakeBW(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}

	dir, err := os.MkdirTemp("", "kedgr-vault-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin = dir
	code := 1
	if err := copyFake(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(fakeBin) // The tests have finished using the copy. Cleanup cannot change their result.
	os.Exit(code)
}

func copyFake() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	return os.WriteFile(fakeBWPath(), binary, 0o755)
}

func fakeBWPath() string {
	name := "bw"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(fakeBin, name)
}

type script struct {
	name string
	argv func(args ...string) []string
}

type runResult struct {
	stdout, stderr string
	code           int
	calls          []fakeCall
	state          fakeState
}

type env struct {
	home, tmp, fakeDir string
	path               string
	session            bool
	stdin              string
	extra              map[string]string
}

func scripts(t *testing.T) []script {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	var result []script
	if runtime.GOOS != "windows" {
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Fatalf("the sh script tests need sh: %v", err)
		}
		if _, err := exec.LookPath("jq"); err != nil {
			t.Fatalf("the sh script tests need jq: %v", err)
		}
		result = append(result, script{"sh", func(args ...string) []string {
			return append([]string{sh, filepath.Join(dir, "kedgr-vault.sh")}, args...)
		}})
	}
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Fatalf("the ps1 script tests need pwsh: %v", err)
		}
		return result
	}
	result = append(result, script{"ps1", func(args ...string) []string {
		argv := []string{pwsh, "-NoLogo", "-NoProfile", "-NonInteractive"}
		if runtime.GOOS == "windows" {
			argv = append(argv, "-ExecutionPolicy", "Bypass")
		}
		return append(append(argv, "-File", filepath.Join(dir, "kedgr-vault.ps1")), args...)
	}})
	return result
}

func newEnv(t *testing.T, st fakeState) *env {
	t.Helper()
	e := &env{
		home:    t.TempDir(),
		tmp:     t.TempDir(),
		fakeDir: t.TempDir(),
		path:    fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		session: true,
		extra:   make(map[string]string),
	}
	if st.Session == "" {
		st.Session = "vault-test-session"
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"state.json": data, "calls.jsonl": nil, "violations.txt": nil} {
		if err := os.WriteFile(filepath.Join(e.fakeDir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *env) keyFile(t *testing.T, project, envName, keyID string, data []byte) string {
	t.Helper()
	dir := filepath.Join(e.home, ".kedgr", "keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, keycopy.FileName(scope.ID{Project: project, Environment: envName}, keyID))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (e *env) read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.fakeDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (e *env) readState(t *testing.T) fakeState {
	t.Helper()
	var st fakeState
	if err := json.Unmarshal(e.read(t, "state.json"), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func (e *env) run(t *testing.T, s script, args ...string) runResult {
	t.Helper()
	argv := s.argv(args...)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if strings.HasPrefix(name, "BW_") || strings.HasPrefix(name, "KEDGR_") {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	path := e.path
	if path == "" {
		path = t.TempDir()
	}
	cmd.Env = append(cmd.Env,
		"PATH="+path, "HOME="+e.home,
		"TMPDIR="+e.tmp, "TMP="+e.tmp, "TEMP="+e.tmp,
		"BITWARDENCLI_APPDATA_DIR="+t.TempDir(),
		"KEDGR_CONFIG="+filepath.Join(e.home, "empty-config.json"),
		fakeDirEnv+"="+e.fakeDir,
	)
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "USERPROFILE="+e.home)
	}
	if e.session {
		cmd.Env = append(cmd.Env, "BW_SESSION="+e.readState(t).Session)
	}
	for name, value := range e.extra {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(e.stdin), &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s %q: %v", s.name, args, ctx.Err())
	}
	result := runResult{
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("%s %q: %v", s.name, args, err)
		}
		result.code = exit.ExitCode()
	}
	if violations := e.read(t, "violations.txt"); len(violations) != 0 {
		t.Errorf("fake command violations:\n%s", violations)
	}
	entries, err := os.ReadDir(e.tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("temporary directory has leftovers: %v", entries)
	}
	calls := json.NewDecoder(bytes.NewReader(e.read(t, "calls.jsonl")))
	for {
		var call fakeCall
		err := calls.Decode(&call)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		result.calls = append(result.calls, call)
	}
	result.state = e.readState(t)
	return result
}

func TestUsageErrors(t *testing.T) {
	for _, s := range scripts(t) {
		t.Run(s.name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				args []string
			}{
				{"no_args", nil},
				{"unknown_command", []string{"nope"}},
				{"missing_folder", []string{"keys", "--folder"}},
				{"conflicting_folder", []string{"keys", "--folder", "X", "--no-folder"}},
				{"invalid_env", []string{"keys", "-e", "Prod"}},
				{"invalid_project", []string{"keys", "--project", "a.b"}},
				{"duplicate_env", []string{"keys", "-e", "prod", "-e", "stage"}},
				{"duplicate_project", []string{"keys", "--project", "shop", "--project", "shop"}},
				{"extra_arg", []string{"keys", "extra"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					got := newEnv(t, fakeState{}).run(t, s, tc.args...)
					if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, "kedgr-vault: ") ||
						!strings.HasSuffix(got.stderr, "\n"+usage) || len(got.calls) != 0 {
						t.Fatalf("exit %d, stdout %q, stderr %q, calls %v", got.code, got.stdout, got.stderr, got.calls)
					}
				})
			}
		})
	}
}

func TestHelp(t *testing.T) {
	for _, s := range scripts(t) {
		t.Run(s.name, func(t *testing.T) {
			for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"keys", "--help"}} {
				t.Run(strings.Join(args, "_"), func(t *testing.T) {
					t.Parallel()
					got := newEnv(t, fakeState{}).run(t, s, args...)
					if got.code != 0 || got.stdout != usage || got.stderr != "" || len(got.calls) != 0 {
						t.Fatalf("exit %d, stdout %q, stderr %q, calls %v", got.code, got.stdout, got.stderr, got.calls)
					}
				})
			}
		})
	}
}

func TestRunScrubsDeveloperEnvironment(t *testing.T) {
	t.Setenv("BW_SESSION", "dev-real-session")
	t.Setenv("KEDGR_CONFIG", `C:\real`)
	t.Setenv("KEDGR_VAULT_DEV_CANARY", "dev-real-session")

	// Usage and help must never call bw, so run the probe directly as the child.
	probe := script{"bw", func(args ...string) []string {
		return append([]string{fakeBWPath()}, args...)
	}}
	for _, marker := range []string{"dev-real-session", `C:\real`} {
		e := newEnv(t, fakeState{Canary: marker})
		e.session = false
		got := e.run(t, probe, "--nointeraction", "status")
		if got.code != 0 || len(got.calls) != 1 {
			t.Fatalf("exit %d, stdout %q, stderr %q, calls %v", got.code, got.stdout, got.stderr, got.calls)
		}
	}
}
