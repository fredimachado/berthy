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

	"berthy/internal/agentclient"
	"berthy/internal/credstore/credtest"
	"berthy/internal/setup"
)

type setupInterruptedServer struct {
	*setupServer
	interrupt func(context.Context) error
	staged    []byte
	sawHash   bool
}

type setupUncertainServer struct {
	*setupServer
	mode             string
	cancel           context.CancelFunc
	sawSwap, sawHash bool
	restarts         int
	swapStarted      chan struct{}
}

func (s *setupUncertainServer) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	if s.mode == "cancel before swap" && strings.Contains(script, "cat > /etc/berthy/agent.json.new") {
		result, err := s.setupServer.Run(ctx, script, stdin)
		s.cancel()
		return result, err
	}
	if strings.Contains(script, "sha256sum /etc/berthy/agent.json") {
		s.sawHash = true
	}
	if strings.Contains(script, "mv -f /etc/berthy/agent.json.new /etc/berthy/agent.json") {
		s.sawSwap = true
		if s.swapStarted != nil {
			close(s.swapStarted)
		}
		if strings.HasPrefix(s.mode, "rollback") {
			return setup.Result{Stdout: []byte("prev_cfg=yes\n")}, nil
		}
		if s.mode == "cancel" {
			s.cancel()
			return setup.Result{}, context.Canceled
		}
		return setup.Result{}, &setup.SSHTransportError{Target: s.Target()}
	}
	if strings.HasPrefix(s.mode, "rollback") && strings.Contains(script, "systemctl restart berthy") {
		s.restarts++
		if s.restarts == 1 {
			return setup.Result{Code: 1}, nil
		}
		return setup.Result{}, errors.New("restart transport lost")
	}
	if strings.HasPrefix(s.mode, "rollback") && script == "/bin/sh /run/berthy-activation-guard.sh no yes now" {
		switch s.mode {
		case "rollback 255":
			return setup.Result{}, &setup.SSHTransportError{Target: s.Target()}
		case "rollback error":
			return setup.Result{}, errors.New("rollback transport lost")
		case "rollback complete":
			return setup.Result{Stdout: []byte("guard=restored\n")}, nil
		}
	}
	return s.setupServer.Run(ctx, script, stdin)
}

func TestSetupShowsUnconfirmedTokenAfterInterruptedSwap(t *testing.T) {
	for _, tc := range []struct {
		mode                   string
		token, swap, uncertain bool
	}{
		{"cancel", true, true, true}, {"255", true, true, true},
		{"rollback 255", true, true, true}, {"rollback error", true, true, true},
		{"rollback complete", false, true, false}, {"cancel before swap", false, false, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			base := freshServer(t, "ops@s1")
			withSetupRunner(t, base)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := &setupUncertainServer{setupServer: base, mode: tc.mode, cancel: cancel}
			var release, landed, abort, done chan struct{}
			if tc.mode == "cancel" || tc.mode == "255" {
				server.swapStarted = make(chan struct{})
				release, landed, abort, done = make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					select {
					case <-server.swapStarted:
					case <-abort:
						return
					}
					select {
					case <-release:
						close(landed)
					case <-abort:
					}
				}()
				defer func() { close(abort); <-done }()
			}
			newSetupRunner = func(string, bool) (setup.Runner, error) { return server, nil }
			store := credtest.NewMemory()
			old := agentclient.TokenStore
			agentclient.TokenStore = store
			t.Cleanup(func() { agentclient.TokenStore = old; store.Wait() })
			var out, errout bytes.Buffer
			args := []string{"-e", "p5", "--host", "ops@s1", "--listen", "172.31.250.10:7710", "--network", "p5net", "--manifest-dir", projectDir(t), "--config", filepath.Join(t.TempDir(), "cli.json"), "--json"}
			if tc.mode != "255" {
				args = append(args, "--show-token")
			}
			code := runSetupWithContext(ctx, args, &out, &errout)
			var report struct {
				OK    bool   `json:"ok"`
				Token string `json:"token"`
				Steps []struct {
					Detail string `json:"detail"`
				} `json:"steps"`
			}
			if code != 1 || json.Unmarshal(out.Bytes(), &report) != nil || report.OK || (report.Token != "") != tc.token || server.sawSwap != tc.swap || server.sawHash || store.Calls() != 0 {
				t.Fatal("unconfirmed swap did not safely report its token")
			}
			if strings.Contains(report.Steps[len(report.Steps)-1].Detail, "token is shown in case the server kept the configuration") != tc.uncertain {
				t.Fatal("uncertain state was not explained")
			}
			if release != nil {
				select {
				case <-landed:
					t.Fatal("remote swap completed before the report")
				default:
				}
				close(release)
				<-landed
			}
		})
	}
}

func (s *setupInterruptedServer) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	if strings.Contains(script, "cat > /etc/berthy/agent.json.new") {
		data, _ := io.ReadAll(stdin)
		s.staged = data
		stdin = bytes.NewReader(data)
	}
	if strings.Contains(script, "systemctl restart berthy") {
		return setup.Result{}, s.interrupt(ctx)
	}
	if script == "sha256sum /etc/berthy/agent.json" {
		s.sawHash = true
		return setup.Result{Stdout: []byte(sha(s.staged) + "  /etc/berthy/agent.json\n")}, nil
	}
	return s.setupServer.Run(ctx, script, stdin)
}

func TestSetupShowsRetainedTokenAfterInterruptedActivation(t *testing.T) {
	base := freshServer(t, "ops@s1")
	withSetupRunner(t, base)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := &setupInterruptedServer{setupServer: base, interrupt: func(context.Context) error {
		cancel()
		return context.Canceled
	}}
	newSetupRunner = func(string, bool) (setup.Runner, error) { return server, nil }
	store := credtest.NewMemory()
	old := agentclient.TokenStore
	agentclient.TokenStore = store
	t.Cleanup(func() { agentclient.TokenStore = old; store.Wait() })
	var out, errout bytes.Buffer
	code := runSetupWithContext(ctx, []string{"-e", "p5", "--host", "ops@s1", "--listen", "172.31.250.10:7710", "--network", "p5net", "--manifest-dir", projectDir(t), "--config", filepath.Join(t.TempDir(), "cli.json"), "--json"}, &out, &errout)
	var report struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	if code != 1 || json.Unmarshal(out.Bytes(), &report) != nil || report.OK || report.Token == "" || server.sawHash || store.Calls() != 0 {
		t.Fatal("interrupted setup did not show the retained token")
	}
}

type setupBackupFailureServer struct {
	*setupServer
	sawSwap bool
}

func (s *setupBackupFailureServer) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	if strings.Contains(script, "mv -f /usr/local/bin/berthy.new /usr/local/bin/berthy") {
		s.sawSwap = true
		return setup.Result{Code: 5, Stdout: []byte("swap=backup-failed\n"), Stderr: []byte("backing up agent state failed\n")}, nil
	}
	return s.setupServer.Run(ctx, script, stdin)
}

func TestSetupWithholdsNewTokenAfterStateBackupFailure(t *testing.T) {
	for _, format := range []string{"json", "human"} {
		t.Run(format, func(t *testing.T) {
			base := installedServer(t, "ops@s1")
			withSetupRunner(t, base)
			server := &setupBackupFailureServer{setupServer: base}
			newSetupRunner = func(string, bool) (setup.Runner, error) { return server, nil }
			// Keep the installed checksum distinct from the staged ELF.
			binary := elfBinary(t)
			f, err := os.OpenFile(binary, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := io.WriteString(f, "replacement")
			closeErr := f.Close()
			if err := errors.Join(writeErr, closeErr); err != nil {
				t.Fatal(err)
			}

			var out, errout bytes.Buffer
			args := []string{"-e", "p5", "--host", "ops@s1", "--listen", "172.31.250.10:7710", "--network", "p5net",
				"--manifest-dir", projectDir(t), "--config", filepath.Join(t.TempDir(), "cli.json"), "--binary", binary, "--new-token", "--show-token"}
			if format == "json" {
				args = append(args, "--json")
			}
			code := runSetupWithContext(context.Background(), args, &out, &errout)
			if code != 1 || !server.sawSwap {
				t.Fatal("setup did not fail during the binary swap")
			}
			if format == "json" {
				var report setupReport
				if err := json.Unmarshal(out.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				last := report.Steps[len(report.Steps)-1]
				if report.OK || last.Step != "service" || last.Status != "failed" || !strings.Contains(last.Detail, "backing up agent state") {
					t.Fatal("JSON did not report the backup failure at the service step")
				}
				if report.Token != "" {
					t.Error("JSON exposed the unusable new token")
				}
			} else if !strings.Contains(out.String(), "backing up agent state") {
				t.Error("human report omitted the state backup failure")
			}
			for _, stream := range []string{out.String(), errout.String()} {
				if strings.Contains(stream, "bty.shop.p5.") {
					t.Error("setup output exposed the unusable new token")
				}
				if strings.Contains(stream, "may have armed a guard") || strings.Contains(stream, "in case the server kept the configuration") {
					t.Error("setup reported guard or token uncertainty after a confirmed backup failure")
				}
			}
		})
	}
}
