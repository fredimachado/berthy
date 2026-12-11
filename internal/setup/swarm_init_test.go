package setup

import (
	"bytes"
	"context"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
)

func TestSwarmInitScriptDiscardsStdoutKeepsStderr(t *testing.T) {
	wantV4 := "docker swarm init --advertise-addr '172.31.250.10' --listen-addr '172.31.250.10:2377' >/dev/null"
	if got := swarmInitScript("172.31.250.10"); got != wantV4 {
		t.Fatalf("swarmInitScript(v4) = %q, want %q", got, wantV4)
	}
	wantV6 := "docker swarm init --advertise-addr 'fd00::1' --listen-addr '[fd00::1]:2377' >/dev/null"
	if got := swarmInitScript("fd00::1"); got != wantV6 {
		t.Fatalf("swarmInitScript(v6) = %q, want %q", got, wantV6)
	}

	t.Run("shell discards stdout token and keeps stderr", func(t *testing.T) {
		dir, tools := shellFixture(t)
		shellTool(t, tools, "docker", `
printf 'Swarm initialized: current node (abc) is now a manager.\n\nTo add a worker to this swarm, run the following command:\n\n    docker swarm join --token SWMTKN-1-x 172.31.250.10:2377\n'
printf 'real swarm stderr failure\n' >&2
exit 1
`)
		cmd := exec.Command("sh", "-c", swarmInitScript("172.31.250.10"))
		cmd.Env = []string{"PATH=" + tools + ":/usr/bin:/bin", "CALLS=" + dir + "/calls"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err == nil {
			t.Fatal("expected non-zero exit from fake docker")
		}
		if stdout.Len() != 0 || strings.Contains(stdout.String(), "SWMTKN-1-x") {
			t.Fatalf("swarm init leaked stdout: %q", stdout.String())
		}
		if strings.TrimSpace(stderr.String()) != "real swarm stderr failure" {
			t.Fatalf("swarm init stderr = %q, want %q", stderr.String(), "real swarm stderr failure")
		}
	})
}

type swarmInitRunner struct {
	initRes Result
	inited  bool
}

func (r *swarmInitRunner) Target() string { return "ops@s1" }

func (r *swarmInitRunner) Run(_ context.Context, script string, _ io.Reader) (Result, error) {
	if strings.Contains(script, "docker swarm init") {
		if r.initRes.Code == 0 {
			r.inited = true
		}
		return r.initRes, nil
	}
	if strings.Contains(script, "uname -s") {
		swarm := "inactive false"
		if r.inited {
			swarm = "active true"
		}
		return Result{Stdout: []byte("os=Linux\narch=x86_64\nsystemd=yes\ndocker=/usr/bin/docker\ndocker_active=active\ndocker_version=27.0.0\nswarm=" + swarm + "\n")}, nil
	}
	return Result{}, nil
}

func TestSwarmStepNeverLeaksJoinTokenFromInitOutput(t *testing.T) {
	const tok = "SWMTKN-1-x"
	const initOut = "Swarm initialized: current node (abc) is now a manager.\n\n    docker swarm join --token " + tok + " 172.31.250.10:2377\n"

	cases := []struct {
		name       string
		res        Result
		wantStatus string
		wantDetail string
	}{
		{
			name:       "success with token on stdout",
			res:        Result{Code: 0, Stdout: []byte(initOut)},
			wantStatus: StatusChanged,
			wantDetail: "turned on Swarm advertising 172.31.250.10",
		},
		{
			name:       "failure with token on stdout and empty stderr",
			res:        Result{Code: 1, Stdout: []byte(initOut)},
			wantStatus: StatusFailed,
			wantDetail: "turning on Swarm: exit code 1",
		},
		{
			name:       "failure keeps stderr and ignores stdout token",
			res:        Result{Code: 1, Stdout: []byte(initOut), Stderr: []byte("Error response from daemon: could not choose an IP address\n")},
			wantStatus: StatusFailed,
			wantDetail: "turning on Swarm: Error response from daemon: could not choose an IP address",
		},
		{
			name:       "failure redacts token if echoed on stderr",
			res:        Result{Code: 1, Stderr: []byte("failed near " + tok + " in init\n")},
			wantStatus: StatusFailed,
			wantDetail: "turning on Swarm: failed near <token> in init",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			log := NewCommandLog(&logBuf)
			raw := &swarmInitRunner{initRes: tc.res}
			s := &Session{
				R:    Recording(raw, log),
				Log:  log,
				Opts: Options{ListenIP: net.ParseIP("172.31.250.10"), ListenPort: 7710, Network: "p5net"},
			}
			var results []StepResult
			Run(t.Context(), s, []Step{{"swarm", swarmStep}}, func(r StepResult) {
				results = append(results, r)
			})
			if len(results) != 1 {
				t.Fatalf("results = %+v", results)
			}
			got := results[0]
			if got.Status != tc.wantStatus || got.Detail != tc.wantDetail {
				t.Fatalf("step = %+v, want status=%q detail=%q", got, tc.wantStatus, tc.wantDetail)
			}
			if strings.Contains(got.Detail, tok) {
				t.Fatalf("step detail leaked join token: %q", got.Detail)
			}
			if strings.Contains(logBuf.String(), tok) {
				t.Fatalf("verbose log leaked join token: %q", logBuf.String())
			}
			if got.Commands != nil {
				for _, cmd := range *got.Commands {
					if strings.Contains(cmd, tok) {
						t.Fatalf("recorded command leaked join token: %q", cmd)
					}
				}
			}
		})
	}
}
