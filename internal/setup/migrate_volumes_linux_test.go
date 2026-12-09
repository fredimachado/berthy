//go:build linux

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The volume check answers no-docker without Docker and docker-stopped when its service is not active, and in both cases
// runs neither Docker nor the helper, so nothing contacts Docker (review F2). With Docker active it runs the helper on the
// socket and the names, or answers no-helper when there is no helper to run.
func TestVolumeCheckScriptUnderSh(t *testing.T) {
	for name, tc := range map[string]struct {
		docker, helper bool
		active         string
		want, ran      string
	}{
		"no Docker":      {active: "active\n", helper: true, want: "no-docker\n"},
		"Docker stopped": {docker: true, active: "inactive\n", helper: true, want: "docker-stopped\n", ran: "systemctl is-active docker\n"},
		"no helper":      {docker: true, active: "active\n", want: "no-helper\n", ran: "systemctl is-active docker\n"},
		"the helper": {docker: true, active: "active\n", helper: true, want: "the helper's line\n",
			ran: "systemctl is-active docker\nkedgr agent handoff-volumes /run/x.sock name1 name2\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			ran := filepath.Join(dir, "ran")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			fake := func(path, name, answer string) {
				t.Helper()
				script := "#!/bin/sh\nprintf '%s\\n' " + shellQuote(name) + "\" $*\" >> " + shellQuote(ran) + "\nprintf '%s' " + shellQuote(answer) + "\n"
				if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			fake(filepath.Join(bin, "systemctl"), "systemctl", tc.active)
			if tc.docker {
				fake(filepath.Join(bin, "docker"), "docker", "")
			}
			kedgr := filepath.Join(dir, "kedgr")
			if tc.helper {
				fake(kedgr, "kedgr", "the helper's line\n")
			}
			cmd := exec.Command("/bin/sh", "-c", volumeCheckScript("h="+shellQuote(kedgr)+"\n", "/run/x.sock", []string{"name1", "name2"}))
			cmd.Env = []string{"PATH=" + bin}
			out, err := cmd.Output()
			if err != nil || string(out) != tc.want {
				t.Fatalf("script answered %q, %v, want %q", out, err, tc.want)
			}
			log, err := os.ReadFile(ran)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if got := strings.ReplaceAll(string(log), kedgr, "kedgr"); got != tc.ran {
				t.Fatalf("ran %q, want %q", got, tc.ran)
			}
		})
	}
}
