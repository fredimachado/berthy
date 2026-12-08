package setup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recordsRunner answers the cleanup records script with the two records' stat lines.
type recordsRunner struct {
	decom, removal string // stat_entry's view: "absent", "... 0 600 1 regular file", or another entry
	scripts        []string
}

func (*recordsRunner) Target() string { return "fixture" }

func (r *recordsRunner) Run(_ context.Context, script string, _ io.Reader) (Result, error) {
	r.scripts = append(r.scripts, script)
	if !strings.HasPrefix(script, "# read cleanup records\n") ||
		!strings.Contains(script, "'/etc/kedgr/decommission-alpha.dev.json' '/etc/kedgr/remove-alpha.dev.json'") {
		return Result{Code: 1}, nil
	}
	var out string
	for _, entry := range []string{r.decom, r.removal} {
		switch {
		case entry == "absent":
			out += "absent\n"
		case strings.HasSuffix(entry, " 0 600 1 regular file"):
			out += "present\n"
		default:
			return Result{Code: 1}, nil
		}
	}
	return Result{Stdout: []byte(out)}, nil
}

// PendingCleanup tells which record a cleanup resumes from, reading both record paths once and changing nothing.
func TestPendingCleanupReadsBothRecords(t *testing.T) {
	const file = "12 40 0 600 1 regular file"
	for name, tc := range map[string]struct {
		decom, removal, want, err string
	}{
		"none":         {"absent", "absent", CleanupNone, ""},
		"decommission": {file, "absent", CleanupDecommission, ""},
		"removal":      {"absent", file, CleanupRemoval, ""},
		"both": {file, file, "", "the server holds both /etc/kedgr/decommission-alpha.dev.json and /etc/kedgr/remove-alpha.dev.json: " +
			"keep both and finish the cleanup by hand"},
		"not a private file": {"12 40 0 644 1 regular file", "absent", "", "could not read the cleanup records"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recordsRunner{decom: tc.decom, removal: tc.removal}
			got, err := PendingCleanup(context.Background(), &Session{R: r, Opts: Options{Project: "alpha", Env: "dev"}})
			if got != tc.want || (err == nil) != (tc.err == "") || err != nil && err.Error() != tc.err || len(r.scripts) != 1 {
				t.Fatalf("PendingCleanup = %q, %v after %d scripts, want %q %q", got, err, len(r.scripts), tc.want, tc.err)
			}
		})
	}
}

// The records script reads the record paths as the agent's records are written: root's, private, one link.
func TestPendingCleanupScriptOnDisk(t *testing.T) {
	r := &recordsRunner{decom: "absent", removal: "absent"}
	if _, err := PendingCleanup(context.Background(), &Session{R: r, Opts: Options{Project: "alpha", Env: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if s := r.scripts[0]; !strings.Contains(s, `*" 0 600 1 regular file") printf 'present\n';;`) || strings.Contains(s, "rm ") {
		t.Fatalf("records script %q", s)
	}
}

// A cleanup is refused while the local CLI entry still names this server, compared on a normalised address: the path is
// ignored and the port defaults to 80. An entry naming its agent by host name gets its own text, even when the name
// would resolve to the new server (plan-39 N39-7, R5-7, n3).
func TestCleanupRefusedWhileEntryNamesOldServer(t *testing.T) {
	for name, tc := range map[string]struct {
		url, listen string
		want        error
	}{
		"this server":               {"http://10.0.0.5:7710", "10.0.0.5:7710", ErrEntryNamesThisServer},
		"this server, a path":       {"http://10.0.0.5:7710/kedgr", "10.0.0.5:7710", ErrEntryNamesThisServer},
		"this server, port 80":      {"http://10.0.0.5", "10.0.0.5:80", ErrEntryNamesThisServer},
		"this server, mapped IPv4":  {"http://[::ffff:10.0.0.5]:7710", "10.0.0.5:7710", ErrEntryNamesThisServer},
		"this server, IPv6":         {"http://[fd00::5]:7710/", "[fd00::5]:7710", ErrEntryNamesThisServer},
		"the new server":            {"http://10.0.0.6:7710", "10.0.0.5:7710", nil},
		"another port":              {"http://10.0.0.5:7711", "10.0.0.5:7710", nil},
		"port 80 against 7710":      {"http://10.0.0.5", "10.0.0.5:7710", nil},
		"a host name":               {"http://agent.example:7710", "10.0.0.5:7710", ErrEntryNamesHost},
		"localhost":                 {"http://localhost:7710", "127.0.0.1:7710", ErrEntryNamesHost},
		"a host name for B, a path": {"http://new.example/kedgr", "10.0.0.5:7710", ErrEntryNamesHost},
	} {
		t.Run(name, func(t *testing.T) {
			opts := cleanupEntryOptions(t, "alpha", "dev", tc.url)
			if err := CheckCleanupEntry(opts, tc.listen); err != tc.want {
				t.Fatalf("CheckCleanupEntry(%s against %s) = %v, want %v", tc.url, tc.listen, err, tc.want)
			}
		})
	}
	t.Run("no entry for the environment", func(t *testing.T) {
		opts := cleanupEntryOptions(t, "alpha", "prod", "http://10.0.0.5:7710")
		if err := CheckCleanupEntry(opts, "10.0.0.5:7710"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a listen address that names no server", func(t *testing.T) {
		opts := cleanupEntryOptions(t, "alpha", "dev", "http://10.0.0.5:7710")
		if err := CheckCleanupEntry(opts, "0.0.0.0:7710"); err == nil || err.Error() != "could not read the server's listen address" {
			t.Fatalf("CheckCleanupEntry = %v", err)
		}
	})
	t.Run("no local configuration", func(t *testing.T) {
		opts := Options{Project: "alpha", Env: "dev", CLIConfig: filepath.Join(t.TempDir(), "absent.json")}
		if err := CheckCleanupEntry(opts, "10.0.0.5:7710"); err != nil {
			t.Fatal(err)
		}
	})
}

func cleanupEntryOptions(t *testing.T, project, env, url string) Options {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "config.json")
	body := `{"projects":{"` + project + `":{"environments":{"` + env + `":{"url":"` + url + `","token_env":"FIXTURE_TOKEN"}}}}}`
	if err := os.WriteFile(cli, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Options{Project: "alpha", Env: "dev", CLIConfig: cli}
}
