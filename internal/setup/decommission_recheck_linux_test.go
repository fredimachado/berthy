//go:build linux

package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"kedgr/internal/scope"
)

// shRunner runs each script with sh on this machine, with bin first on PATH, as the server would run it.
type shRunner struct{ bin string }

func (shRunner) Target() string { return "this machine" }

func (r shRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = stdin
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return Result{Stdout: out.Bytes(), Stderr: errs.Bytes(), Code: exit.ExitCode()}, nil
	}
	return Result{Stdout: out.Bytes(), Stderr: errs.Bytes()}, err
}

func identityOf(t *testing.T, path string) fileIdentity {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return fileIdentity{Device: uint64(st.Dev), Inode: st.Ino} //nolint:unconvert // Dev is uint32 on some Linux architectures.
}

// The generated re-check, run under sh: the key's ID is read through setpriv as the agent user (review S7-F7), and only
// when the key path still has the recorded identity and is a regular file. A key that is gone, or a FIFO or anything else
// in its place, is never opened, so a FIFO with no writer cannot hang cleanup (review S7-F6).
func TestDecommissionRecheckScriptReadsTheKeyIDSafely(t *testing.T) {
	const keyID = "c42f09266aabacab"
	setup := func(t *testing.T, answer string) (*Session, string, string) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		// The fake setpriv records its arguments and answers in place of the helper it would run.
		calls := filepath.Join(dir, "setpriv-calls")
		fake := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\nprintf '%s\\n' '" + answer + "'\n"
		if err := os.WriteFile(filepath.Join(bin, "setpriv"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		retired := filepath.Join(dir, "agent.json.retired")
		if err := os.WriteFile(retired, decomConfig, 0o600); err != nil {
			t.Fatal(err)
		}
		key := filepath.Join(dir, "key")
		if err := os.WriteFile(key, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
		d := &decommission{ID: scope.ID{Project: "alpha", Environment: "dev"}, ConfigSHA: configDigest(decomConfig), StateDir: filepath.Join(dir, "state"),
			KeyFile: key, KeyIdentity: identityOf(t, key), KeyID: keyID, Attempt: movedAttempt, RetiredPath: retired}
		return &Session{R: shRunner{bin: bin}, Opts: decomOpts(), decommission: d}, key, calls
	}
	helperCalls := func(t *testing.T, calls string) string {
		t.Helper()
		b, err := os.ReadFile(calls)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
		t.Skip("this machine has an agent configuration")
	}

	t.Run("present key", func(t *testing.T) {
		s, key, calls := setup(t, keyID)
		if err := s.recheckDecommission(context.Background()); err != nil {
			t.Fatalf("recheck: %v", err)
		}
		want := "--reuid=kedgr --regid=kedgr --clear-groups " + binPath + " agent handoff-key-id alpha dev " + key + "\n"
		if got := helperCalls(t, calls); got != want {
			t.Fatalf("setpriv calls = %q, want %q", got, want)
		}
	})
	t.Run("another key in place", func(t *testing.T) {
		s, _, _ := setup(t, "0123456789abcdef")
		if err := s.recheckDecommission(context.Background()); err == nil || err.Error() != errDecommissionMismatch(s.decommission.ID).Error() {
			t.Fatalf("recheck: %v", err)
		}
	})
	t.Run("key gone", func(t *testing.T) {
		s, key, calls := setup(t, keyID)
		if err := os.Remove(key); err != nil {
			t.Fatal(err)
		}
		if err := s.recheckDecommission(context.Background()); err != nil {
			t.Fatalf("recheck: %v", err)
		}
		if got := helperCalls(t, calls); got != "" {
			t.Fatalf("setpriv ran for a key that is gone: %q", got)
		}
	})
	t.Run("another file in place", func(t *testing.T) {
		s, key, calls := setup(t, keyID)
		if err := os.Rename(key, key+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(key, bytes.Repeat([]byte{8}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.recheckDecommission(context.Background()); err == nil || err.Error() != errDecommissionMismatch(s.decommission.ID).Error() {
			t.Fatalf("recheck: %v", err)
		}
		if got := helperCalls(t, calls); got != "" {
			t.Fatalf("setpriv ran for a file with another identity: %q", got)
		}
	})
	t.Run("a symlink with its own identity", func(t *testing.T) {
		s, key, calls := setup(t, keyID)
		if err := os.Rename(key, key+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(key+".old", key); err != nil {
			t.Fatal(err)
		}
		s.decommission.KeyIdentity = identityOf(t, key)
		if err := s.recheckDecommission(context.Background()); err == nil || err.Error() != errDecommissionMismatch(s.decommission.ID).Error() {
			t.Fatalf("recheck: %v", err)
		}
		if got := helperCalls(t, calls); got != "" {
			t.Fatalf("setpriv ran for a symlink: %q", got)
		}
	})
	for _, recorded := range []string{"the old key's identity", "the FIFO's own identity"} {
		t.Run("a FIFO with "+recorded, func(t *testing.T) {
			s, key, calls := setup(t, keyID)
			// The old key is kept aside, so the FIFO cannot take its inode number.
			if err := os.Rename(key, key+".old"); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(key, 0o600); err != nil {
				t.Fatal(err)
			}
			if recorded == "the FIFO's own identity" {
				s.decommission.KeyIdentity = identityOf(t, key)
			} else if s.decommission.KeyIdentity == identityOf(t, key) {
				t.Fatal("the FIFO has the old key's identity")
			}
			if err := s.recheckDecommission(context.Background()); err == nil || err.Error() != errDecommissionMismatch(s.decommission.ID).Error() {
				t.Fatalf("recheck: %v", err)
			}
			if got := helperCalls(t, calls); got != "" {
				t.Fatalf("setpriv ran for a FIFO: %q", got)
			}
		})
	}
}
