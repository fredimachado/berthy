package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/setup"
)

func writeServerOpClusterManifest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	yml := `project: shop
servers:
  s1:
    ssh: ops@s1
    address: 10.0.0.1
    agent: true
  api2:
    ssh: ops@api2
    address: 10.0.0.2
apps:
  web:
    kind: image
    image: ghcr.io/acme/web
    roles:
      web:
        replicas: 2
`
	if err := os.WriteFile(filepath.Join(dir, "kedgr.yml"), []byte(yml), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

type fakeServerCLIRunner struct {
	target     string
	sudo       bool
	scripts    []string
	opResult   setup.Result
	opErr      error
	unregCode  int
	unregErr   error
	connectErr error
}

func (r *fakeServerCLIRunner) Target() string { return r.target }
func (r *fakeServerCLIRunner) SetSudo(v bool) { r.sudo = v }
func (r *fakeServerCLIRunner) Run(_ context.Context, script string, _ io.Reader) (setup.Result, error) {
	r.scripts = append(r.scripts, script)
	switch {
	case strings.Contains(script, "id -u"):
		if r.connectErr != nil {
			return setup.Result{}, r.connectErr
		}
		return setup.Result{Stdout: []byte("1000\nops\n")}, nil
	case strings.Contains(script, " agent server-op "):
		return r.opResult, r.opErr
	case strings.HasPrefix(script, "cat /etc/kedgr/agent.json"):
		return setup.Result{Stdout: []byte(`{"listen":"127.0.0.1:7700","docker_socket":"/var/run/docker.sock","cluster":{"state_dir":"/var/lib/kedgr/cluster","key_file":"/etc/kedgr/cluster.key"},"environments":[{"project":"shop","environment":"prod","state_dir":"/var/lib/kedgr/shop-prod","key_file":"/etc/kedgr/shop-prod.key","tokens":[{"name":"a","digest":"` + strings.Repeat("a", 64) + `","scope":"admin"}]}]}`)}, nil
	case strings.Contains(script, " agent server-unregister "):
		return setup.Result{Code: r.unregCode}, r.unregErr
	default:
		return setup.Result{Code: 0}, nil
	}
}

func TestServerOpUsageFirst(t *testing.T) {
	emptyDir := t.TempDir()
	saved := newSetupRunner
	t.Cleanup(func() { newSetupRunner = saved })
	var sshCalls int
	newSetupRunner = func(host string, local bool) (setup.Runner, error) {
		sshCalls++
		return nil, errors.New("unexpected SSH call")
	}

	cases := [][]string{
		// Missing NAME
		{"server", "drain", "-e", "prod", "--manifest-dir", emptyDir},
		{"server", "activate", "-e", "prod", "--manifest-dir", emptyDir},
		{"server", "remove", "-e", "prod", "--manifest-dir", emptyDir},
		// Extra argument
		{"server", "drain", "api2", "extra", "-e", "prod", "--manifest-dir", emptyDir},
		// Arguments after --
		{"server", "drain", "api2", "-e", "prod", "--manifest-dir", emptyDir, "--", "extra"},
		{"server", "drain", "--", "api2", "-e", "prod", "--manifest-dir", emptyDir},
		{"server", "--", "drain", "api2", "-e", "prod", "--manifest-dir", emptyDir},
		// Missing / unknown subcommand
		{"server", "-e", "prod"},
		{"server", "bounce", "api2", "-e", "prod", "--manifest-dir", emptyDir},
		// --timeout on activate or remove
		{"server", "activate", "api2", "-e", "prod", "--timeout", "5m", "--manifest-dir", emptyDir},
		{"server", "remove", "api2", "-e", "prod", "--timeout", "5m", "--manifest-dir", emptyDir},
		// Missing -e
		{"server", "drain", "api2", "--manifest-dir", emptyDir},
	}
	for _, args := range cases {
		var out, errs bytes.Buffer
		code := Run(args, &out, &errs)
		if code != 2 || out.Len() != 0 || !strings.Contains(errs.String(), "usage: kedgr server <list|drain|activate|remove>") {
			t.Errorf("%v: code=%d out=%q err=%q, want exit 2 usage", args, code, out.String(), errs.String())
		}
	}
	if sshCalls != 0 {
		t.Fatalf("usage refusals opened %d SSH runners, want 0", sshCalls)
	}
}

func TestServerOpEmptyEnvFlagRefusedEvenWithKEDGRENV(t *testing.T) {
	mdir := writeServerOpClusterManifest(t)
	t.Setenv("KEDGR_ENV", "prod")

	saved := newSetupRunner
	t.Cleanup(func() { newSetupRunner = saved })
	var sshCalls int
	r := &fakeServerCLIRunner{
		target:   "ops@s1",
		opResult: setup.Result{Stdout: []byte("activated api2\n")},
	}
	newSetupRunner = func(host string, local bool) (setup.Runner, error) {
		sshCalls++
		return r, nil
	}

	for _, action := range []string{"drain", "activate", "remove"} {
		var out, errs bytes.Buffer
		code := Run([]string{"server", action, "api2", "-e", "", "--manifest-dir", mdir}, &out, &errs)
		if code != 2 || out.Len() != 0 || !strings.Contains(errs.String(), "usage: kedgr server <list|drain|activate|remove>") {
			t.Fatalf("%s -e '': code=%d out=%q err=%q, want exit 2 usage", action, code, out.String(), errs.String())
		}
	}
	if sshCalls != 0 {
		t.Fatalf("explicit empty -e opened %d SSH runners, want 0", sshCalls)
	}

	// Omitting -e still falls back to KEDGR_ENV.
	var out, errs bytes.Buffer
	code := Run([]string{"server", "activate", "api2", "--manifest-dir", mdir}, &out, &errs)
	if code != 0 || errs.Len() != 0 || out.String() != "activated api2\n" || sshCalls != 1 {
		t.Fatalf("omitted -e with KEDGR_ENV=prod: code=%d out=%q err=%q sshCalls=%d", code, out.String(), errs.String(), sshCalls)
	}
}

func TestServerDrainActivateRemoveEndToEnd(t *testing.T) {
	mdir := writeServerOpClusterManifest(t)

	t.Run("drain text and json", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		var gotHost string
		r := &fakeServerCLIRunner{
			target:   "ops@s1",
			opResult: setup.Result{Stdout: []byte("drained api2; every moved task is ready elsewhere\n")},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) {
			gotHost = host
			return r, nil
		}

		var out, errs bytes.Buffer
		code := Run([]string{"server", "drain", "api2", "-e", "prod", "--manifest-dir", mdir, "--timeout", "2m"}, &out, &errs)
		if code != 0 || errs.Len() != 0 || out.String() != "drained api2; every moved task is ready elsewhere\n" {
			t.Fatalf("drain: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
		if gotHost != "ops@s1" {
			t.Fatalf("connected to %q, want ops@s1", gotHost)
		}
		if !r.sudo {
			t.Fatal("expected sudo enabled for non-root login ops")
		}
		foundOp := false
		for _, sc := range r.scripts {
			if strings.Contains(sc, "setpriv --reuid=kedgr --regid=kedgr --init-groups /usr/local/bin/kedgr agent server-op drain 'api2' 'ops' --timeout '2m0s'") {
				foundOp = true
			}
		}
		if !foundOp {
			t.Fatalf("scripts did not run server-op drain through setpriv: %q", r.scripts)
		}

		out.Reset()
		errs.Reset()
		code = Run([]string{"server", "drain", "api2", "-e", "prod", "--manifest-dir", mdir, "--json"}, &out, &errs)
		if code != 0 || errs.Len() != 0 {
			t.Fatalf("drain --json: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
		var rep serverOpReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal json: %v (%q)", err, out.String())
		}
		if !rep.OK || rep.Action != "drain" || rep.Server != "api2" || rep.Environment != "prod" || rep.Detail != "drained api2; every moved task is ready elsewhere" {
			t.Fatalf("report = %+v", rep)
		}
	})

	t.Run("activate ok and already active", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:   "ops@s1",
			opResult: setup.Result{Stdout: []byte("api2 is not drained\n")},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "activate", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		if code != 0 || errs.Len() != 0 || out.String() != "api2 is not drained\n" {
			t.Fatalf("activate: code=%d out=%q err=%q", code, out.String(), errs.String())
		}

		r.opResult = setup.Result{Stdout: []byte("activated api2\n")}
		out.Reset()
		errs.Reset()
		code = Run([]string{"server", "activate", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		if code != 0 || errs.Len() != 0 || out.String() != "activated api2\n" {
			t.Fatalf("activate drained: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
	})

	t.Run("remove deletes node then unregisters once", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:   "ops@s1",
			opResult: setup.Result{Stdout: []byte("removed api2 node " + opAPI2NodeID + "\n")},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		if code != 0 || errs.Len() != 0 || out.String() != "removed api2\n" {
			t.Fatalf("remove: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
		unregCalls := 0
		for _, sc := range r.scripts {
			if strings.Contains(sc, "agent server-unregister "+opAPI2NodeID) {
				unregCalls++
			}
		}
		if unregCalls != 1 {
			t.Fatalf("expected 1 server-unregister call, got %d in %q", unregCalls, r.scripts)
		}
	})

	t.Run("remove dry-run does not unregister", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:   "ops@s1",
			opResult: setup.Result{Stdout: []byte("would remove api2 node " + opAPI2NodeID + "\n")},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir, "--dry-run"}, &out, &errs)
		if code != 0 || errs.Len() != 0 || out.String() != "would remove api2\n" {
			t.Fatalf("remove --dry-run: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
		for _, sc := range r.scripts {
			if strings.Contains(sc, "server-unregister") {
				t.Fatalf("dry-run ran server-unregister: %q", sc)
			}
		}
	})

	t.Run("ssh transport failure", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:     "ops@s1",
			connectErr: &setup.SSHTransportError{Target: "ops@s1"},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "drain", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		if code != 1 || !strings.Contains(errs.String(), "SSH connection to ops@s1 failed") {
			t.Fatalf("transport error: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
	})
}

func TestServerRemovePartialOutcome(t *testing.T) {
	mdir := writeServerOpClusterManifest(t)

	t.Run("node deleted but unregister failed", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:    "ops@s1",
			opResult:  setup.Result{Stdout: []byte("removed api2 node " + opAPI2NodeID + "\n")},
			unregCode: 22,
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		want := "removed api2 from Swarm, but could not unregister it from the agent: the server was not unregistered; kedgr.service is running. Check kedgr.service on the agent's server and remove the stale registration from the cluster state"
		if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), want) {
			t.Fatalf("partial remove: code=%d out=%q err=%q, want %q", code, out.String(), errs.String(), want)
		}
		// Must not emit a generated shell command.
		for _, forbidden := range []string{"sudo ", "systemctl ", "server-unregister", opAPI2NodeID} {
			if strings.Contains(errs.String(), forbidden) {
				t.Errorf("partial remove stderr contains generated command token %q: %q", forbidden, errs.String())
			}
		}

		// JSON mode returns one object with ok=false and the same fixed guidance.
		out.Reset()
		errs.Reset()
		code = Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir, "--json"}, &out, &errs)
		if code != 1 || errs.Len() != 0 {
			t.Fatalf("partial remove --json: code=%d out=%q err=%q", code, out.String(), errs.String())
		}
		var rep serverOpReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal json: %v (%q)", err, out.String())
		}
		if rep.OK || rep.Error != want {
			t.Fatalf("report = %+v, want error %q", rep, want)
		}
	})

	t.Run("exit 23 unregistered but kedgr.service did not come up", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:    "ops@s1",
			opResult:  setup.Result{Stdout: []byte("removed api2 node " + opAPI2NodeID + "\n")},
			unregCode: 23,
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		want := "removed api2 from Swarm and unregistered it from the agent, but kedgr.service did not come up. Check and restart kedgr.service on the agent's server"
		if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), want) {
			t.Fatalf("exit 23 remove: code=%d out=%q err=%q, want %q", code, out.String(), errs.String(), want)
		}
		for _, forbidden := range []string{"could not unregister", "stale registration", "sudo ", "systemctl ", "server-unregister", opAPI2NodeID} {
			if strings.Contains(errs.String(), forbidden) {
				t.Errorf("exit 23 stderr contains forbidden text %q: %q", forbidden, errs.String())
			}
		}
	})

	t.Run("unconfirmed unregister directs verification before cleanup", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code int
			err  error
		}{
			{"transport drop", 0, errors.New("ssh dropped")},
			{"unknown exit", 1, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				saved := newSetupRunner
				t.Cleanup(func() { newSetupRunner = saved })
				r := &fakeServerCLIRunner{
					target:    "ops@s1",
					opResult:  setup.Result{Stdout: []byte("removed api2 node " + opAPI2NodeID + "\n")},
					unregCode: tc.code,
					unregErr:  tc.err,
				}
				newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

				var out, errs bytes.Buffer
				code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
				want := "removed api2 from Swarm, but could not confirm whether it was unregistered from the agent or whether kedgr.service came up. Check kedgr.service and the cluster state on the agent's server before cleaning up any stale registration"
				if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), want) {
					t.Fatalf("unconfirmed remove: code=%d out=%q err=%q, want %q", code, out.String(), errs.String(), want)
				}
				for _, forbidden := range []string{"could not unregister", "sudo ", "systemctl ", "server-unregister", opAPI2NodeID} {
					if strings.Contains(errs.String(), forbidden) {
						t.Errorf("unconfirmed stderr contains forbidden text %q: %q", forbidden, errs.String())
					}
				}
			})
		}
	})

	t.Run("node deleted but malformed node ID refuses unregister", func(t *testing.T) {
		saved := newSetupRunner
		t.Cleanup(func() { newSetupRunner = saved })
		r := &fakeServerCLIRunner{
			target:   "ops@s1",
			opResult: setup.Result{Stdout: []byte("removed api2 node BAD-ID\n")},
		}
		newSetupRunner = func(host string, local bool) (setup.Runner, error) { return r, nil }

		var out, errs bytes.Buffer
		code := Run([]string{"server", "remove", "api2", "-e", "prod", "--manifest-dir", mdir}, &out, &errs)
		want := "removed api2 from Swarm, but could not read its node ID to unregister it from the agent; check kedgr.service and server list on the agent's server"
		if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), want) {
			t.Fatalf("malformed node id: code=%d out=%q err=%q, want %q", code, out.String(), errs.String(), want)
		}
		for _, sc := range r.scripts {
			if strings.Contains(sc, "server-unregister") {
				t.Fatalf("ran server-unregister on malformed node ID: %q", sc)
			}
		}
	})
}
