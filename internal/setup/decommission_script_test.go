package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The service step's script counts the agent as disabled only on an explicit "disabled": an answer it cannot read, or
// another state such as enabled-runtime, makes it stop and disable the service and then fail its own check, so cleanup
// never goes on to retire the configuration (review S7-F1).
func TestStopServiceScriptNeedsAnExplicitDisabled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script needs sh")
	}
	run := func(t *testing.T, active, enabled string, canDisable bool, stuck ...string) (out string, code int, calls string) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "active"), []byte(active+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The fake systemctl logs each call, answers show from the active file, and is-enabled with $ENABLED until a
		// disable that works leaves the disabled mark.
		fake := `echo "$1" >> "$DIR/log"
case "$1" in
  show) cat "$DIR/active";;
  is-enabled) if [ -e "$DIR/disabled" ]; then echo disabled; exit 1; fi; eval "$ENABLED";;
  stop) [ -n "$STUCK" ] || echo inactive > "$DIR/active";;
  disable) if [ -n "$CAN_DISABLE" ]; then : > "$DIR/disabled"; fi;;
esac
exit 0
`
		if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"+fake), 0o755); err != nil {
			t.Fatal(err)
		}
		can := ""
		if canDisable {
			can = "yes"
		}
		cmd := exec.Command("sh", "-c", stopServiceScript)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "DIR="+dir, "ENABLED="+enabled, "CAN_DISABLE="+can, "STUCK="+strings.Join(stuck, ""))
		b, err := cmd.Output()
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		log, _ := os.ReadFile(filepath.Join(dir, "log")) // An absent log means systemctl never ran, which the comparison reports.
		return string(b), code, strings.Join(strings.Fields(string(log)), ",")
	}
	for name, enabled := range map[string]string{
		"no answer":       "exit 1",
		"enabled-runtime": "echo enabled-runtime; exit 0",
		"masked":          "echo masked; exit 1",
	} {
		t.Run(name, func(t *testing.T) {
			out, code, calls := run(t, "inactive", enabled, false)
			if code == 0 || out != "" || !strings.Contains(calls, "stop,disable") {
				t.Fatalf("inactive and %s: printed %q, exit %d, calls %q; want stop and disable, then a failed check", name, out, code, calls)
			}
		})
	}
	if out, code, calls := run(t, "inactive", "echo disabled; exit 1", false); out != "clean\n" || code != 0 || strings.Contains(calls, "stop") {
		t.Fatalf("already disabled: printed %q, exit %d, calls %q", out, code, calls)
	}
	if out, code, calls := run(t, "active", "echo enabled; exit 0", true, "stuck"); out != "" || code == 0 || !strings.Contains(calls, "stop,disable") {
		t.Fatalf("a service that keeps running: printed %q, exit %d, calls %q", out, code, calls)
	}
	if out, code, calls := run(t, "active", "echo enabled; exit 0", true); out != "changed\n" || code != 0 || !strings.Contains(calls, "stop,disable") {
		t.Fatalf("running: printed %q, exit %d, calls %q", out, code, calls)
	}
}
