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
	"slices"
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

func testKeysScripts(t *testing.T, scenario func(*testing.T, script)) {
	t.Helper()
	for _, s := range scripts(t) {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			scenario(t, s)
		})
	}
}

func newKeysEnv(t *testing.T, st fakeState) *env {
	t.Helper()
	e := newEnv(t, st)
	e.keyFile(t, "shop", "prod", "91c0aa11bb22cc33", make([]byte, 32))
	return e
}

func checkKeysFailure(t *testing.T, got runResult, stderr string, commands ...string) {
	t.Helper()
	if got.code != 1 || got.stdout != "" || got.stderr != stderr || len(got.calls) != len(commands) {
		t.Fatalf("exit %d, stdout %q, stderr %q, calls %v; want exit 1, empty stdout, stderr %q, commands %v",
			got.code, got.stdout, got.stderr, got.calls, stderr, commands)
	}
	for i, command := range commands {
		call := got.calls[i]
		if call.Tool != "bw" || !slices.Contains(call.Args, command) {
			t.Fatalf("call %d = %+v; want bw %s", i, call, command)
		}
	}
}

func TestBwMissing(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{})
		e.path = ""
		checkKeysFailure(t, e.run(t, s, "keys"),
			"kedgr-vault: bw is not on PATH: install the Bitwarden CLI\n")
	})
}

func TestLockedVault(t *testing.T) {
	const locked = "kedgr-vault: the vault is locked: unlock it with bw, set BW_SESSION, then run this again\n"
	t.Run("without_session", func(t *testing.T) {
		testKeysScripts(t, func(t *testing.T, s script) {
			e := newKeysEnv(t, fakeState{})
			e.session = false
			checkKeysFailure(t, e.run(t, s, "keys"), locked, "status")
		})
	})
	t.Run("with_developer_session", func(t *testing.T) {
		const developerSession = "dev-real-session"
		t.Setenv("BW_SESSION", developerSession)
		testKeysScripts(t, func(t *testing.T, s script) {
			e := newKeysEnv(t, fakeState{Session: developerSession, Canary: developerSession})
			e.session = false
			checkKeysFailure(t, e.run(t, s, "keys"), locked, "status")
		})
	})
}

func TestNotLoggedIn(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{Status: "unauthenticated"})
		checkKeysFailure(t, e.run(t, s, "keys"),
			"kedgr-vault: bw is not logged in: log in and unlock with bw, set BW_SESSION, then run this again\n",
			"status")
	})
}

func TestKeyIdBackfill(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{Backfill: true})
		got := e.run(t, s, "keys")
		if strings.Contains(got.stderr, "    at ") {
			t.Errorf("bw stack trace leaked: %q", got.stderr)
		}
		checkKeysFailure(t, got,
			"kedgr-vault: bw failed with KeyIdBackfillError: this bw calls an endpoint that Vaultwarden does not serve yet (dani-garcia/vaultwarden#7750).\n"+
				"kedgr-vault: use bw 2026.8.0 with Vaultwarden until it does.\n", "status", "sync")
	})
}

func TestEveryBwCallIsNonInteractive(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		got := newKeysEnv(t, fakeState{}).run(t, s, "keys")
		if len(got.calls) < 2 || !slices.Contains(got.calls[0].Args, "status") || !slices.Contains(got.calls[1].Args, "sync") {
			t.Fatalf("calls %v; want bw status followed by bw sync", got.calls)
		}
		if strings.Contains(got.stdout, "Syncing complete.") || strings.Contains(got.stderr, "Syncing complete.") {
			t.Error("bw sync output leaked")
		}
		for _, call := range got.calls {
			if !slices.Contains(call.Args, "--nointeraction") || slices.ContainsFunc(call.Args, func(arg string) bool {
				return arg == "--session" || strings.HasPrefix(arg, "--session=")
			}) {
				t.Errorf("bw arguments = %q; want --nointeraction and no --session", call.Args)
			}
		}
	})
}

func TestBwFailureIsFixedText(t *testing.T) {
	const canary = "kedgr-vault-canary-stderr"
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{Fail: map[string]fakeFailure{"sync": {Stderr: canary, Code: 7}}})
		got := e.run(t, s, "keys")
		if strings.Contains(got.stdout, canary) || strings.Contains(got.stderr, canary) {
			t.Error("bw diagnostic leaked")
		}
		checkKeysFailure(t, got, "kedgr-vault: bw could not sync the vault (exit 7)\n", "status", "sync")
	})
}

func TestBwFailureWithEmptyStderr(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{Fail: map[string]fakeFailure{"sync": {Code: 7}}})
		checkKeysFailure(t, e.run(t, s, "keys"),
			"kedgr-vault: bw could not sync the vault (exit 7)\n", "status", "sync")
	})
}

func TestInheritedBwOutputVariables(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{Fail: map[string]fakeFailure{"sync": {Stderr: "fixture failure"}}})
		e.extra = map[string]string{
			"BW_CLEANEXIT": "1", "BW_RESPONSE": "true", "BW_RAW": "true", "BW_PRETTY": "true", "BW_QUIET": "true",
		}
		checkKeysFailure(t, e.run(t, s, "keys"),
			"kedgr-vault: bw could not sync the vault (exit 1)\n", "status", "sync")
	})
}

func (e *env) runPowerShell(t *testing.T, s script, command string) runResult {
	t.Helper()
	argv := s.argv()
	fileFlag := slices.Index(argv, "-File")
	e.extra["KEDGR_VAULT_TEST_SCRIPT"] = argv[fileFlag+1]
	return e.run(t, script{"ps1 caller", func(_ ...string) []string {
		return append(argv[:fileFlag:fileFlag], "-Command", command)
	}})
}

func TestPowerShellRestoresCallerSettings(t *testing.T) {
	for _, s := range scripts(t) {
		if s.name != "ps1" {
			continue
		}
		const wrapper = `
$env:BW_CLEANEXIT = '1'
$env:BW_RESPONSE = 'true'
$env:BW_PRETTY = 'caller'
[Console]::OutputEncoding = [Text.Encoding]::ASCII
function Write-CallerSettings {
    [Console]::WriteLine((ConvertTo-Json -Compress -InputObject @(
        $LASTEXITCODE, $env:BW_CLEANEXIT, $env:BW_RESPONSE, $env:BW_RAW,
        $env:BW_PRETTY, $env:BW_QUIET, [Console]::OutputEncoding.CodePage
    )))
}
& $env:KEDGR_VAULT_TEST_SCRIPT --help
Write-CallerSettings
& $env:KEDGR_VAULT_TEST_SCRIPT keys
Write-CallerSettings
exit 0
`
		got := newKeysEnv(t, fakeState{}).runPowerShell(t, s, wrapper)
		want := usage + "[0,\"1\",\"true\",null,\"caller\",null,20127]\n" +
			"[1,\"1\",\"true\",null,\"caller\",null,20127]\n"
		if got.code != 0 || got.stdout != want || got.stderr != "kedgr-vault: keys is not implemented yet\n" {
			t.Errorf("caller exit %d, stdout %q, stderr %q; want stdout %q", got.code, got.stdout, got.stderr, want)
		}
		if len(got.calls) != 2 || !slices.Equal(got.calls[0].Args, []string{"--nointeraction", "status"}) ||
			!slices.Equal(got.calls[1].Args, []string{"--nointeraction", "sync"}) {
			t.Errorf("calls %v; want bw status followed by bw sync", got.calls)
		}
		return
	}
	t.Skip("pwsh is unavailable")
}

func TestKeysCannotMakeWorkFolder(t *testing.T) {
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newKeysEnv(t, fakeState{})
		file := filepath.Join(e.home, "not-a-directory")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		const want = "kedgr-vault: could not make a private temporary folder\n"
		if s.name == "ps1" {
			// PowerShell uses a valid temp path to initialize its Temp drive.
			e.extra["KEDGR_VAULT_TEST_BAD_TEMP"] = file
			got := e.runPowerShell(t, s, `
$env:TMPDIR = $env:KEDGR_VAULT_TEST_BAD_TEMP
$env:TMP = $env:KEDGR_VAULT_TEST_BAD_TEMP
$env:TEMP = $env:KEDGR_VAULT_TEST_BAD_TEMP
& $env:KEDGR_VAULT_TEST_SCRIPT keys
exit $LASTEXITCODE
`)
			checkKeysFailure(t, got, want)
			return
		}
		e.extra = map[string]string{"TMPDIR": file, "TMP": file, "TEMP": file}
		checkKeysFailure(t, e.run(t, s, "keys"), want)
	})
}

func TestStatusShape(t *testing.T) {
	for _, tc := range []struct{ name, output string }{
		{"malformed", "not json"},
		{"array", `[{"status":"unlocked"}]`},
		{"non_string", `{"status":false}`},
		{"wrong_field_case", `{"Status":"unlocked"}`},
		{"two_objects", `{"status":"unlocked"} {"status":"unlocked"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newKeysEnv(t, fakeState{Garbage: map[string]string{"status": tc.output}})
				checkKeysFailure(t, e.run(t, s, "keys"),
					"kedgr-vault: bw could not report its status (unexpected output)\n", "status")
			})
		})
	}
}

func TestKeysNoCopies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{
		{"missing", func(*testing.T, string) {}},
		{"notes_only", func(t *testing.T, dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"lookalikes", func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "kedgr.shop.prod.3f2a9c01e4b7d210.key"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"kedgr.Shop.prod.91c0aa11bb22cc33.key", "kedgr.shop.prod.ABCDEF0123456789.key", "kedgr.shop.sta_ge.91c0aa11bb22cc33.key"} {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newEnv(t, fakeState{})
				dir := filepath.Join(e.home, ".kedgr", "keys")
				tc.prepare(t, dir)
				checkKeysFailure(t, e.run(t, s, "keys"), "kedgr-vault: no key copies to save in "+dir+"\n")
			})
		})
	}
}
