package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berthy/internal/agent"
	"berthy/internal/credstore/credtest"
	"berthy/internal/state"
)

type outcomeRunner struct {
	stage    string
	calls    []string
	restarts int
}

type journalExitRunner struct {
	*outcomeRunner
	journalCode, rollbackCode int
}

func TestJournalTailKeepsStartupDiagnosticsLocal(t *testing.T) {
	const diagnostic = "shop/lab: cannot open state" + agent.StartupDiagnosticSeparator + "open /private/key: no such file"
	const want = "shop/lab: cannot open state | serving stopped"
	for _, tc := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"json", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(tc.handler(&output)).With("source", "private metadata", "msg", "metadata named like the message")
			logger.Info(diagnostic)
			logger.Info("serving stopped")
			r := &agentFake{journal: output.String()}
			if got, err := journalTail(t.Context(), r); err != nil || got != want {
				t.Fatalf("journal tail = %q, %v, want %q", got, err, want)
			}
		})
	}
	r := &agentFake{journal: diagnostic + "\nserving stopped\n"}
	if got, err := journalTail(t.Context(), r); err != nil || got != want {
		t.Fatalf("plain journal tail = %q, %v, want %q", got, err, want)
	}
}

func TestJournalTailReturnsOnlyPublicMessages(t *testing.T) {
	var bind, stopped bytes.Buffer
	const bindFailure = `listen tcp 127.0.0.1:7710: bind: cannot assign requested address for "local\agent"` + "\ncheck listen address"
	const plain = "berthy.service: Failed with result 'exit-code'."
	slog.New(slog.NewJSONHandler(&bind, nil)).Info(bindFailure, "source", "private metadata")
	slog.New(slog.NewTextHandler(&stopped, nil)).Info("stopped", "source", "private metadata")
	r := &agentFake{journal: bind.String() + plain + "\n", journalStderr: stopped.String()}
	want := strings.ReplaceAll(bindFailure, "\n", " ") + " | " + plain + " | stopped"
	if got, err := journalTail(t.Context(), r); err != nil || got != want {
		t.Fatalf("journal tail = %q, %v, want %q", got, err, want)
	}
}

func TestJournalTailOfBindFailure(t *testing.T) {
	const message = `cannot listen on 192.168.255.254:7710: this server does not have that address; if its address changed, give it back (see "The server's address changed" in the user guide)`
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var journal bytes.Buffer
			agent.File{LogFormat: format}.NewLogger(&journal).Error(message)
			if got, err := journalTail(t.Context(), &agentFake{journal: journal.String()}); err != nil || got != message {
				t.Fatalf("journal tail = %q, %v, want %q", got, err, message)
			}
		})
	}
}

func TestJournalTailOfStartupStateFailures(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		for _, tc := range []struct {
			name, public string
		}{
			{"hosted database", "shop/lab: cannot open state"},
			{"cluster database", "cannot open cluster state"},
			{"cluster missing key", "cannot open cluster state"},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				clusterDir, appDir := filepath.Join(root, "cluster"), filepath.Join(root, "app")
				clusterKey, appKey := filepath.Join(root, "cluster-key"), filepath.Join(root, "app-key")
				for _, dir := range []string{clusterDir, appDir} {
					if err := os.Mkdir(dir, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if tc.name == "hosted database" {
					if err := state.CopyTestDatabase(clusterDir); err != nil {
						t.Fatal(err)
					}
				}
				for _, key := range []string{clusterKey, appKey} {
					if tc.name == "cluster missing key" && key == clusterKey {
						continue
					}
					if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if strings.HasSuffix(tc.name, "database") {
					dir := clusterDir
					if tc.name == "hosted database" {
						dir = appDir
					}
					if err := os.WriteFile(filepath.Join(dir, "state.db"), bytes.Repeat([]byte("invalid fixture\n"), 256), 0600); err != nil {
						t.Fatal(err)
					}
				}
				f := agent.File{
					Listen: "127.0.0.1:7710", LogFormat: format,
					Cluster: agent.ClusterConfig{StateDir: clusterDir, KeyFile: clusterKey},
					Environments: []agent.Hosted{{Project: "shop", Environment: "lab", StateDir: appDir, KeyFile: appKey,
						Tokens: []agent.Token{{Digest: agent.Digest("fixture"), Scope: "admin"}}}},
				}
				var output bytes.Buffer
				logger := f.NewLogger(&output)
				h, err := agent.Open(agent.Shared{Log: logger}, f)
				if tc.name == "hosted database" {
					if err != nil {
						t.Fatal(err)
					}
					h.Close()
				} else {
					if err == nil {
						h.Close()
						t.Fatal("cluster startup unexpectedly succeeded")
					}
					if tc.name == "cluster missing key" {
						_, detail, marked := strings.Cut(err.Error(), agent.StartupDiagnosticSeparator)
						if !marked || detail == "" || !errors.Is(err, os.ErrNotExist) {
							t.Errorf("missing key did not stay in a marked local detail: %v", err)
						}
					}
					// The agent command logs the error returned by Open.
					logger.Info(err.Error())
				}
				journal := output.String()
				if strings.Contains(journal, "file is not a database") || strings.Contains(journal, "SQLITE_NOTADB") {
					t.Errorf("driver detail reached the journal: %s", journal)
				}
				if got, err := journalTail(t.Context(), &agentFake{journal: journal}); err != nil || got != tc.public {
					t.Errorf("journal tail = %q, %v, want %q", got, err, tc.public)
				}
			})
		}
	}
}

func TestJournalTailDropsMalformedMarkedRecords(t *testing.T) {
	private := agent.StartupDiagnosticSeparator + "open /private/key"
	var valid bytes.Buffer
	slog.New(slog.NewTextHandler(&valid, nil)).Info("serving stopped")
	for _, malformed := range []string{
		`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"broken` + private,
		`time=2026-01-01T00:00:00Z level=INFO msg="broken` + private,
	} {
		r := &agentFake{journal: malformed + "\n", journalStderr: valid.String()}
		if got, err := journalTail(t.Context(), r); err != nil || got != "serving stopped" {
			t.Errorf("journal tail = %q, %v, want only the valid message", got, err)
		}
	}
}

func (r *journalExitRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if strings.HasPrefix(script, "journalctl") {
		r.calls = append(r.calls, script)
		return Result{Code: r.journalCode}, nil
	}
	if r.rollbackCode != 0 && script == "/bin/sh "+guardPath+" no yes now" {
		r.calls = append(r.calls, script)
		return Result{Code: r.rollbackCode}, nil
	}
	return r.outcomeRunner.Run(ctx, script, stdin)
}

func TestJournalExitDoesNotPreventRollback(t *testing.T) {
	for _, tc := range []struct {
		journal, rollback int
		want              ConfigOutcome
	}{
		{1, 0, ConfigPrevious}, {255, 0, ConfigPrevious}, {255, 255, ConfigUnconfirmed},
	} {
		t.Run(fmt.Sprintf("journal_%d_rollback_%d", tc.journal, tc.rollback), func(t *testing.T) {
			r := &journalExitRunner{outcomeRunner: &outcomeRunner{}, journalCode: tc.journal, rollbackCode: tc.rollback}
			err := Activate(context.Background(), r, "127.0.0.1:7710", Staged{Config: true}, time.Second)
			found := false
			for _, script := range r.calls {
				if script == "/bin/sh "+guardPath+" no yes now" {
					found = true
				}
			}
			if !found {
				t.Fatal("journal exit prevented rollback")
			}
			var ae *ActivateError
			if !errors.As(err, &ae) || ae.ConfigOutcome != tc.want {
				t.Fatal("the configuration outcome did not reflect rollback")
			}
		})
	}
}

type uncertainSetupRunner struct {
	*agentFake
	swap bool
	hash bool
}

func (r *uncertainSetupRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if strings.Contains(script, "sha256sum "+configPath) {
		r.hash = true
	}
	if strings.Contains(script, "mv -f "+configPath+".new "+configPath) {
		r.swap = true
		return Result{}, &SSHTransportError{Target: r.Target()}
	}
	return r.agentFake.Run(ctx, script, stdin)
}

func TestUnconfirmedTokenIsNotAnAdminCredential(t *testing.T) {
	f := freshAgentServer(t)
	r := &uncertainSetupRunner{agentFake: f}
	store := credtest.NewMemory()
	s := agentSession(t, r, elfFile(t, emX86), false, func(o *Options) { o.Tokens = store; o.Getenv = func(string) string { return "" } })
	_, ok := runSteps(s)
	if ok || !r.swap || r.hash || s.Token == "" || s.TokenLive || !s.TokenUncertain || s.AdminToken() != "" || store.Calls() != 0 {
		t.Fatal("unconfirmed token became a live admin credential")
	}
}

func (r *outcomeRunner) Target() string { return "fixture" }
func (r *outcomeRunner) Run(_ context.Context, script string, _ io.Reader) (Result, error) {
	r.calls = append(r.calls, script)
	switch {
	case strings.Contains(script, "sha256sum "+configPath):
		return Result{}, errors.New("unexpected hash inquiry")
	case strings.Contains(script, "mv -f "+configPath+".new "+configPath):
		switch r.stage {
		case "swap cancelled":
			return Result{}, context.Canceled
		case "swap 255":
			return Result{}, &SSHTransportError{Target: r.Target()}
		}
		if r.stage == "stop error" || r.stage == "stop 255" {
			return Result{}, nil
		}
		if r.stage == "binary rollback error" {
			return Result{Stdout: []byte("prev_bin=yes\n")}, nil
		}
		return Result{Stdout: []byte("prev_cfg=yes\n")}, nil
	case strings.HasPrefix(script, "journalctl") && r.stage == "journal error":
		return Result{}, errors.New("journal transport lost")
	case strings.HasPrefix(script, "journalctl") && r.stage == "journal 255":
		return Result{Code: 255}, nil
	case strings.HasPrefix(script, "/bin/sh "+guardPath+" "):
		switch r.stage {
		case "rollback error", "binary rollback error", "stop error", "after rollback":
			return Result{}, errors.New("transport lost")
		case "rollback 255", "stop 255":
			return Result{}, &SSHTransportError{Target: r.Target()}
		}
		if strings.Contains(script, " no no now") {
			return Result{Stdout: []byte("guard=stopped\n")}, nil
		}
		return Result{Stdout: []byte("guard=restored\n")}, nil
	case strings.Contains(script, "systemctl restart berthy"):
		r.restarts++
		if r.stage == "recovery answers" && r.restarts == 2 {
			return Result{}, nil
		}
		if r.stage == "restart error" || r.stage == "after rollback" && r.restarts == 2 {
			return Result{}, errors.New("transport lost")
		}
		return Result{Code: 1}, nil
	}
	return Result{}, nil
}

func TestActivationReportsConfigurationOutcome(t *testing.T) {
	for _, tc := range []struct{ stage, want string }{
		{"already cancelled", "previous"}, {"swap cancelled", "unconfirmed"}, {"swap 255", "unconfirmed"},
		{"rollback 255", "unconfirmed"}, {"rollback error", "unconfirmed"},
		{"after rollback", "unconfirmed"}, {"restart error", "unconfirmed"}, {"journal error", "unconfirmed"}, {"journal 255", "previous"}, {"stop error", "retained"}, {"stop 255", "retained"}, {"binary rollback error", "retained"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.stage == "already cancelled" {
				cancel()
			}
			r := &outcomeRunner{stage: tc.stage}
			err := Activate(ctx, r, "127.0.0.1:7710", Staged{Config: true, Binary: tc.stage == "binary rollback error"}, time.Second)
			var ae *ActivateError
			if !errors.As(err, &ae) {
				t.Fatal("activation did not report its configuration outcome")
			}
			if string(ae.ConfigOutcome) != tc.want {
				t.Fatalf("configuration outcome is not %s", tc.want)
			}
			if (tc.stage == "already cancelled" || tc.stage == "swap cancelled") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation cause was lost")
			}
			if tc.stage == "already cancelled" && len(r.calls) != 0 {
				t.Fatal("a swap was attempted after cancellation")
			}
			for _, script := range r.calls {
				if strings.Contains(script, "sha256sum "+configPath) {
					t.Fatal("activation made a second remote inquiry")
				}
			}
		})
	}
}
