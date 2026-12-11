package setup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakeSSH(t *testing.T, body string) *SSH {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture requires Unix")
	}
	path := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return &SSH{Dest: "ops@s1", Program: path}
}

func TestSSHTransportExit(t *testing.T) {
	for _, login := range []bool{false, true} {
		for _, code := range []string{"255", "1"} {
			t.Run(code+map[bool]string{true: "_login", false: "_run"}[login], func(t *testing.T) {
				r := fakeSSH(t, "echo private-out; echo private-err >&2; exit "+code)
				r.SetSudo(true)
				var res Result
				var err error
				if login {
					res, err = r.runSSHLogin(context.Background(), "id")
				} else {
					res, err = r.Run(context.Background(), "id", nil)
				}
				if code == "255" {
					var transport *SSHTransportError
					if !errors.As(err, &transport) || transport.Target != "ops@s1" || !strings.Contains(err.Error(), "ops@s1") || strings.Contains(err.Error(), "private") || len(res.Stdout) > 0 || len(res.Stderr) > 0 || res.Code != 0 {
						t.Fatalf("result=%+v err=%v", res, err)
					}
				} else if err != nil || res.Code != 1 || !strings.Contains(string(res.Stdout), "private-out") || !strings.Contains(string(res.Stderr), "private-err") {
					t.Fatalf("result=%+v err=%v", res, err)
				}
			})
		}
	}
	if runtime.GOOS == "linux" {
		res, err := (&Local{}).Run(context.Background(), "exit 255", nil)
		if err != nil || res.Code != 255 {
			t.Fatalf("local=%+v err=%v", res, err)
		}
	}
}

func TestSSHHostKeyAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		diagnostic, want string
		hint             bool
	}{
		{"Host key verification failed.", "Host key verification failed", true},
		{"Connection refused", "Connection refused", false},
	} {
		t.Run(tc.diagnostic, func(t *testing.T) {
			r := fakeSSH(t, "echo '"+tc.diagnostic+"' >&2; exit 255")
			_, err := Connect(context.Background(), r)
			var transport *SSHTransportError
			if !errors.As(err, &transport) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "connect once with ssh ops@s1") != tc.hint {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestSSHKeepaliveTimeoutUsesSafeDiagnostic(t *testing.T) {
	r := fakeSSH(t, `echo 'Timeout, server private-server not responding. private-secret' >&2; echo private-stdout; exit 255`)
	res, err := r.Run(context.Background(), "id", nil)
	var transport *SSHTransportError
	if !errors.As(err, &transport) || err.Error() != "SSH connection to ops@s1 failed: Connection timed out" || len(res.Stdout) != 0 || len(res.Stderr) != 0 || res.Code != 0 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
}

func TestSSHRefusedKeyLoginNamesTheGuide(t *testing.T) {
	r := fakeSSH(t, `echo 'ops@s1: Permission denied (publickey,password). private-secret' >&2; echo private-out; exit 255`)
	_, err := Connect(context.Background(), r)
	want := `could not run commands on ops@s1: SSH connection to ops@s1 failed: Permission denied: the server refused key login, and setup never types a password; see "Log in with a key, and sudo without a password" in the user guide`
	var transport *SSHTransportError
	if !errors.As(err, &transport) || err.Error() != want || strings.Contains(err.Error(), "private") {
		t.Fatalf("err=%v", err)
	}
}

func TestSudoProbeConnectionFailure(t *testing.T) {
	r := fakeSSH(t, `case "$*" in *"sudo -n true"*) exit 255;; *) printf '1000\nops\n';; esac`)
	_, err := Connect(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "SSH connection to ops@s1 failed") {
		t.Fatalf("err=%v", err)
	}
}

func TestRootLoginNeverExecutesSudo(t *testing.T) {
	dir, tools := shellFixture(t)
	shellTool(t, tools, "id", `case "$1" in -u) echo 0;; -un) echo root;; *) exit 1;; esac`)
	shellTool(t, tools, "sudo", `echo called > "$SUDO_MARKER"; exit 1`)
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SUDO_MARKER", filepath.Join(dir, "sudo-called"))
	r := fakeSSH(t, `for arg do last=$arg; done; exec /bin/sh -c "$last"`)
	login, err := Connect(context.Background(), r)
	if err != nil || login.User != "root" || login.Sudo || r.sudo {
		t.Fatalf("login=%+v err=%v", login, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sudo-called")); !os.IsNotExist(err) {
		t.Fatalf("sudo executed or stat failed: %v", err)
	}
}

func TestConnectSecondCallOnSudoRunnerKeepsSudo(t *testing.T) {
	// When the remote command is wrapped in "sudo -n ", report root (0); without sudo, report ops (1000).
	// Also count how many times the SSH binary is invoked.
	t.Run("raw SSH reuses first login without a second probe", func(t *testing.T) {
		countFile := filepath.Join(t.TempDir(), "calls")
		r := fakeSSH(t, `echo x >> '`+countFile+`'; for arg do last=$arg; done; case "$last" in "sudo -n "*) printf '0\nroot\n';; *) printf '1000\nops\n';; esac`)
		first, err := Connect(context.Background(), r)
		if err != nil || first.User != "ops" || !first.Sudo || !r.sudo {
			t.Fatalf("first Connect = %+v (r.sudo=%v) err=%v", first, r.sudo, err)
		}
		second, err := Connect(context.Background(), r)
		if err != nil || second.User != "ops" || !second.Sudo || !r.sudo {
			t.Fatalf("second Connect = %+v (r.sudo=%v) err=%v, want ops with sudo kept", second, r.sudo, err)
		}
		calls, err := os.ReadFile(countFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(calls), "x\n"); got != 1 {
			t.Fatalf("Connect invoked ssh %d times, want 1", got)
		}
	})

	t.Run("Recording SSH reuses first login and keeps sudo", func(t *testing.T) {
		countFile := filepath.Join(t.TempDir(), "calls")
		raw := fakeSSH(t, `echo x >> '`+countFile+`'; for arg do last=$arg; done; case "$last" in "sudo -n "*) printf '0\nroot\n';; *) printf '1000\nops\n';; esac`)
		r := Recording(raw, NewCommandLog(io.Discard))
		first, err := Connect(context.Background(), r)
		if err != nil || first.User != "ops" || !first.Sudo || !raw.sudo {
			t.Fatalf("first Connect = %+v (raw.sudo=%v) err=%v", first, raw.sudo, err)
		}
		second, err := Connect(context.Background(), r)
		if err != nil || second.User != "ops" || !second.Sudo || !raw.sudo {
			t.Fatalf("second Connect = %+v (raw.sudo=%v) err=%v, want ops with sudo kept", second, raw.sudo, err)
		}
		calls, err := os.ReadFile(countFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(calls), "x\n"); got != 1 {
			t.Fatalf("Recording Connect invoked ssh %d times, want 1", got)
		}
	})

	t.Run("unconnected SSH with sudo preset still probes without sudo", func(t *testing.T) {
		r := fakeSSH(t, `for arg do last=$arg; done; case "$last" in "sudo -n "*) printf '0\nroot\n';; *) printf '1000\nops\n';; esac`)
		r.SetSudo(true)
		login, err := Connect(context.Background(), r)
		if err != nil || login.User != "ops" || !login.Sudo || !r.sudo {
			t.Fatalf("Connect with sudo preset = %+v (r.sudo=%v) err=%v, want ops with sudo kept", login, r.sudo, err)
		}
	})

	t.Run("UnregisterServer on connected sudo SSH reads root-only agent.json", func(t *testing.T) {
		cfg := `{"listen":"127.0.0.1:7710","docker_socket":"/var/run/docker.sock","cluster":{"state_dir":"/var/lib/kedgr/cluster","key_file":"/etc/kedgr/cluster.key"},"environments":[{"project":"shop","environment":"prod","state_dir":"/var/lib/kedgr/shop-prod","key_file":"/etc/kedgr/shop-prod.key","tokens":[{"name":"a","digest":"` + strings.Repeat("a", 64) + `","scope":"admin"}]}]}`
		r := fakeSSH(t, `for arg do last=$arg; done
case "$last" in
  "sudo -n "*)
    case "$last" in
      *"id -u"*) printf '0\nroot\n' ;;
      *"cat /etc/kedgr/agent.json"*) printf '%s\n' '`+cfg+`' ;;
      *) exit 0 ;;
    esac ;;
  *)
    case "$last" in
      *"id -u"*) printf '1000\nops\n' ;;
      *"cat /etc/kedgr/agent.json"*) echo "permission denied" >&2; exit 1 ;;
      *) exit 0 ;;
    esac ;;
esac`)
		login, err := Connect(context.Background(), r)
		if err != nil || !login.Sudo || !r.sudo {
			t.Fatalf("Connect = %+v (r.sudo=%v) err=%v", login, r.sudo, err)
		}
		if err := UnregisterServer(context.Background(), r, registerNodeID); err != nil {
			t.Fatalf("UnregisterServer on connected sudo SSH: %v", err)
		}
	})
}

func TestRestartConnectionFailureLeavesRecoveryToServer(t *testing.T) {
	for _, staged := range []Staged{{Config: true}, {}} {
		t.Run(map[bool]string{true: "armed", false: "unarmed"}[staged.Config], func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			r := fakeSSH(t, `case "$*" in *"systemctl restart kedgr"*) echo restart >> '`+calls+`'; exit 255;; *"mv -f"*) echo swap >> '`+calls+`'; echo prev_cfg=yes;; *) echo later >> '`+calls+`';; esac`)
			err := Activate(context.Background(), r, "127.0.0.1:7710", staged, time.Second)
			b, e := os.ReadFile(calls)
			if e != nil {
				t.Fatal(e)
			}
			want := "restart\n"
			if staged.Config {
				want = "swap\nrestart\n"
			}
			var transport *SSHTransportError
			var activation *ActivateError
			if string(b) != want || !errors.As(err, &transport) || !errors.As(err, &activation) || (staged.Config && activation.ConfigOutcome != ConfigUnconfirmed) || !strings.Contains(err.Error(), "SSH connection to ops@s1 failed") {
				t.Fatalf("calls=%q err=%v", b, err)
			}
		})
	}
}
