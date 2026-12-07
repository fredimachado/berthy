package setup

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// stagingFixture puts a fake sudo first on PATH that records its standard input, as sudo's log_input does, and passes it on
// to the command it runs, with STAGER_PID set to the shell that ran it. Staging goes to a temporary parent folder, because
// macOS has no /dev/shm. It returns the recorded input's path and the staging parent.
func stagingFixture(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the runner's scripts need sh")
	}
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "sudo-input")
	fake := "#!/bin/sh\n[ \"$1\" = -n ] || exit 99\nshift\nSTAGER_PID=$PPID\nexport STAGER_PID\ntee \"$SUDO_INPUT_RECORD\" | \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SUDO_INPUT_RECORD", record)
	parent := t.TempDir()
	old, oldDisk := stageParent, diskStageParent
	stageParent, diskStageParent = parent, t.TempDir()
	t.Cleanup(func() { stageParent, diskStageParent = old, oldDisk })
	return record, parent
}

// stagedRuns are the two ways a sudo script with standard input runs: Local, and the command line ssh hands the server's
// shell, which is sh.
func stagedRuns() map[string]func(context.Context, string, []byte) (Result, error) {
	return map[string]func(context.Context, string, []byte) (Result, error){
		"local": func(ctx context.Context, script string, in []byte) (Result, error) {
			return (&Local{sudo: true}).Run(ctx, script, bytes.NewReader(in))
		},
		"ssh": func(ctx context.Context, script string, in []byte) (Result, error) {
			stdin := bytes.NewReader(in)
			return runProcess(ctx, "sh", []string{"-c", remoteCommand(true, inputStage(stdin), script)}, stdin)
		},
	}
}

func TestSudoInputNeverReachesSudo(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			record, _ := stagingFixture(t)
			secret := []byte("bty.secret-token-'quoted'-$HOME\n")
			res, err := run(context.Background(), "cat", secret)
			if err != nil || res.Code != 0 {
				t.Fatalf("run: code %d, err %v, stderr %q", res.Code, err, res.Stderr)
			}
			if !bytes.Equal(res.Stdout, secret) {
				t.Errorf("the script read %q, want the whole secret", res.Stdout)
			}
			recorded, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("the fake sudo did not run: %v", err)
			}
			if len(recorded) != 0 {
				t.Errorf("sudo received %q on its standard input", recorded)
			}
		})
	}
}

func TestStagedRunKeepsTheScriptsExitCode(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			stagingFixture(t)
			res, err := run(context.Background(), "cat >/dev/null; exit 7", []byte("x"))
			if err != nil || res.Code != 7 {
				t.Fatalf("code %d, err %v, want 7", res.Code, err)
			}
		})
	}
}

func TestStagedInputIsRemoved(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			_, parent := stagingFixture(t)
			for _, script := range []string{"cat >/dev/null", "cat >/dev/null; exit 3"} {
				if _, err := run(context.Background(), script, []byte("secret")); err != nil {
					t.Fatal(err)
				}
				left, err := os.ReadDir(parent)
				if err != nil {
					t.Fatal(err)
				}
				if len(left) != 0 {
					t.Errorf("%q left %d entries in the staging folder", script, len(left))
				}
			}
		})
	}
}

func TestStagingFailureIsRefused(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			_, parent := stagingFixture(t)
			stageParent = filepath.Join(parent, "missing")
			marker := filepath.Join(t.TempDir(), "ran")
			res, err := run(context.Background(), "touch "+shellQuote(marker), []byte("secret"))
			if err != nil {
				t.Fatal(err)
			}
			if res.Code != stageFailed {
				t.Errorf("code %d, want %d", res.Code, stageFailed)
			}
			if got := failureText(res); got != "setup could not stage its input in "+stageParent {
				t.Errorf("failure text %q", got)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("the script ran after staging failed: %v", err)
			}
		})
	}
}

// Another user must not be able to replace the private folder in the parent, because the root shell opens the staged input
// by path: a parent writable by others needs the sticky bit.
func TestStagingChecksTheParent(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
		ok   bool
	}{
		{"private", 0o700, true},
		{"sticky", 0o777 | os.ModeSticky, true},
		{"world-writable", 0o777, false},
		{"group-writable", 0o770, false},
	} {
		for name, run := range stagedRuns() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				_, parent := stagingFixture(t)
				if err := os.Chmod(parent, tc.mode); err != nil {
					t.Fatal(err)
				}
				marker := filepath.Join(t.TempDir(), "ran")
				res, err := run(context.Background(), "cat >/dev/null; touch "+shellQuote(marker), []byte("secret"))
				if err != nil {
					t.Fatal(err)
				}
				_, statErr := os.Stat(marker)
				if tc.ok {
					if res.Code != 0 || statErr != nil {
						t.Fatalf("code %d, stderr %q, script ran: %v", res.Code, res.Stderr, statErr)
					}
					return
				}
				if res.Code != stageFailed {
					t.Errorf("code %d, want %d", res.Code, stageFailed)
				}
				want := "setup will not stage its input in " + parent + ": it must belong to root or the login user, and be sticky or writable only by its owner"
				if got := failureText(res); got != want {
					t.Errorf("failure text %q", got)
				}
				if !os.IsNotExist(statErr) {
					t.Errorf("the script ran in an unsafe parent: %v", statErr)
				}
			})
		}
	}
}

// A signal to the stager while the script runs ends the command with 129 once the script finishes, and the trap still removes
// the staged input.
func TestStagerSignalStillRemovesTheInput(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			_, parent := stagingFixture(t)
			res, err := run(context.Background(), `cat >/dev/null; kill -TERM "$STAGER_PID"`, []byte("secret"))
			if err != nil {
				t.Fatal(err)
			}
			if res.Code != 129 {
				t.Errorf("code %d, want 129; stderr %q", res.Code, res.Stderr)
			}
			left, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Errorf("the signal left %d entries in the staging folder", len(left))
			}
		})
	}
}

func TestStagedInputKeepsEveryByte(t *testing.T) {
	in := make([]byte, 0, 512)
	for i := range 256 {
		in = append(in, byte(i))
	}
	in = append(in, in...)
	in[len(in)-1] = 'x' // no trailing newline
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			stagingFixture(t)
			res, err := run(context.Background(), "cat", in)
			if err != nil || res.Code != 0 {
				t.Fatalf("code %d, err %v, stderr %q", res.Code, err, res.Stderr)
			}
			if !bytes.Equal(res.Stdout, in) {
				t.Errorf("the script read %d bytes that differ from the %d sent", len(res.Stdout), len(in))
			}
		})
	}
}

// Only the staged copy is private: the script runs under the login shell's umask, as it does without standard input.
func TestStagedInputIsPrivate(t *testing.T) {
	for name, run := range stagedRuns() {
		t.Run(name, func(t *testing.T) {
			_, parent := stagingFixture(t)
			plain, err := runProcess(context.Background(), "sh", []string{"-c", "umask"}, nil)
			if err != nil || plain.Code != 0 {
				t.Fatalf("umask: %v", err)
			}
			script := "umask; ls -ld " + shellQuote(parent) + "/kedgr-in.*; ls -l " + shellQuote(parent) + "/kedgr-in.*/in"
			res, err := run(context.Background(), script, []byte("secret"))
			if err != nil || res.Code != 0 {
				t.Fatalf("code %d, err %v, stderr %q", res.Code, err, res.Stderr)
			}
			lines := strings.Split(string(res.Stdout), "\n")
			if len(lines) < 3 || lines[0]+"\n" != string(plain.Stdout) {
				t.Fatalf("output %q, want the umask %q first", res.Stdout, plain.Stdout)
			}
			if !strings.HasPrefix(lines[1], "drwx------") || !strings.HasPrefix(lines[2], "-rw-------") {
				t.Errorf("staged modes: %q", lines[1:3])
			}
		})
	}
}

// A run without standard input, or as root, keeps the plain command: nothing is staged.
func TestUnstagedRunsKeepTheirCommand(t *testing.T) {
	if got := remoteCommand(true, "", "id"); got != `sudo -n sh -c 'id'` {
		t.Errorf("sudo without stdin: %q", got)
	}
	if got := remoteCommand(false, stageParent, "cat"); got != `sh -c 'cat'` {
		t.Errorf("root with stdin: %q", got)
	}
	name, args := localArgs(false, stageParent, "cat")
	if name != "sh" || strings.Join(args, " ") != "-c cat" {
		t.Errorf("local root with stdin: %s %q", name, args)
	}
	name, args = localArgs(true, stageParent, "cat")
	if name != "sh" || len(args) != 2 || args[0] != "-c" || args[1] != stagedCommand(stageParent, "cat") {
		t.Errorf("local sudo with stdin: %s %q", name, args)
	}
}

// An input marked StageOnDisk, a moved state, is staged under diskStageParent instead of memory, as a private file (0600)
// that has no name left by the time the script reads it: a killed stager cannot leave it behind (review S6-F5). Nothing
// is named under the parent when the script ends, whether it succeeds or fails, sudo never sees the input, and nothing
// is staged in memory (slice 6 Q1).
func TestDiskStagedInputIsPrivateAndRemoved(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the disk stager hands the root script its input through /proc")
	}
	runs := map[string]func(context.Context, string, io.Reader) (Result, error){
		"local": func(ctx context.Context, script string, in io.Reader) (Result, error) {
			return (&Local{sudo: true}).Run(ctx, script, in)
		},
		"ssh": func(ctx context.Context, script string, in io.Reader) (Result, error) {
			return runProcess(ctx, "sh", []string{"-c", remoteCommand(true, inputStage(in), script)}, in)
		},
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			record, memory := stagingFixture(t)
			disk := diskStageParent
			// The script reports what is named under the parent, the mode and link count of its input as the root shell
			// sees them, what is in memory, then the input.
			script := "d=$(find " + shellQuote(disk) + " -mindepth 1 | wc -l)\n" +
				"f=$(stat -L -c '%a/%h' /dev/stdin)\n" +
				"m=$(find " + shellQuote(memory) + " -mindepth 1 | wc -l)\n" +
				"echo $d $f $m $(cat)\n"
			for code, tail := range map[int]string{0: "", 3: "exit 3\n"} {
				res, err := run(context.Background(), script+tail, StageOnDisk(strings.NewReader("moved-state")))
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Fields(string(res.Stdout)); !slices.Equal(got, []string{"0", "600/0", "0", "moved-state"}) || res.Code != code {
					t.Errorf("script %q: exit %d, printed %q, want an unnamed private file, nothing in memory", tail, res.Code, got)
				}
				for _, dir := range []string{disk, memory} {
					if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
						t.Errorf("script%q left %v in %s (%v)", tail, left, dir, err)
					}
				}
				if recorded, err := os.ReadFile(record); err != nil || len(recorded) != 0 {
					t.Errorf("sudo received %q (%v)", recorded, err)
				}
			}
		})
	}
}
