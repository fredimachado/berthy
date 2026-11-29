package setup

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestProbeCapturesIngressInspectFailure(t *testing.T) {
	for _, tc := range []struct{ name, inspect, want string }{
		{"failure with stderr", `echo '[{"Subnet":"10.1.0.0/24"}]'; echo 'private-inspect-detail' >&2; exit 1`, "ingress_error=yes"},
		{"failure without stderr", `exit 1`, "ingress_error=yes"},
		{"successful empty IPAM", `echo '[]'`, "ingress_subnets=[]"},
		{"successful IPAM with warning", `echo 'warning' >&2; echo '[{"Subnet":"10.1.0.0/24"}]'`, `ingress_subnets=[{"Subnet":"10.1.0.0/24"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, tools := shellFixture(t)
			shellTool(t, tools, "ip", `echo "2: eth0 inet 192.168.50.5/24 scope global eth0"`)
			shellTool(t, tools, "systemctl", `case "$1" in is-active) echo active;; is-enabled) echo enabled;; esac`)
			shellTool(t, tools, "docker", `case "$1 $2" in
				"info --format") echo 'active true';;
				"network inspect") case "$*" in *ingress) `+tc.inspect+`;; *) echo 'overlay swarm true p5net [{"Subnet":"172.20.0.0/24"}]';; esac;;
				*) echo 'Docker version 29.9.3, build test';;
			esac`)
			script, _, _ := strings.Cut(fmt.Sprintf(probeScript, shellQuote("p5net")), "f=/etc/berthy/agent.json")
			cmd := exec.Command("sh", "-c", script+"\nexit 0\n")
			cmd.Env = append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("probe: %v: %s", err, out)
			}
			if !strings.Contains(string(out), tc.want+"\n") {
				t.Errorf("probe output = %q, want %q", out, tc.want)
			}
			if strings.Contains(string(out), "private-inspect-detail") {
				t.Errorf("probe exposed inspect stderr: %q", out)
			}
			if tc.name == "failure with stderr" && strings.Contains(string(out), "ingress_subnets=") {
				t.Errorf("failed inspect supplied subnet: %q", out)
			}
		})
	}
}
