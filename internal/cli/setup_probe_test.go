package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/agentclient"
	"kedgr/internal/monitor"
	"kedgr/internal/setup"
)

type setupProbeTransport func(*http.Request) (*http.Response, error)

func (f setupProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSetupProbeDoctorSharesDeadlineWithLegacyRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const scoped = "/v1/projects/shop/environments/staging/doctor"
		const legacy = "/v1/environments/staging/agent"
		start := time.Now()
		var paths []string
		var legacyStarted time.Duration
		client := agentclient.NewHTTPClient()
		client.Transport = setupProbeTransport(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == legacy {
				legacyStarted = time.Since(start)
			}
			timer := time.NewTimer(18 * time.Second)
			defer timer.Stop()
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-timer.C:
			}
			status := http.StatusNotFound
			if r.URL.Path == legacy {
				status = http.StatusOK
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		base := &url.URL{Scheme: "http", Host: "127.0.0.1:7710"}
		var out, errout bytes.Buffer
		code := setupProbeDoctor(client, base, "shop/staging", strings.NewReader("test-token\n"+setup.ClusterSecretEnd), &out, &errout)
		if !slices.Equal(paths, []string{scoped, legacy}) || legacyStarted != 18*time.Second {
			t.Fatalf("requests: %v, legacy started at %s", paths, legacyStarted)
		}
		if elapsed := time.Since(start); elapsed != 30*time.Second || code != 1 || out.Len() != 0 {
			t.Fatalf("doctor took %s, want 30s (exit %d, stdout %q, stderr %q)", elapsed, code, &out, &errout)
		}
	})
}

func TestAgentSetupProbeHealth(t *testing.T) {
	t.Run("version", func(t *testing.T) {
		withStdin(t, "")
		var out, errout bytes.Buffer
		if code := Run([]string{"agent", "setup-probe", "version"}, &out, &errout); code != 0 ||
			out.String() != "kedgr-setup-probe/2\n" || errout.Len() != 0 {
			t.Fatalf("version: exit %d, stdout %q, stderr %q", code, &out, &errout)
		}
	})

	for _, tt := range []struct {
		name   string
		status int
		code   int
	}{
		{"ready", http.StatusOK, 0},
		{"redirect", http.StatusFound, 1},
		{"unavailable", http.StatusServiceUnavailable, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/healthz" || r.Header.Get("Authorization") != "" {
					t.Error("expected an unauthenticated GET /healthz")
				}
				w.Header().Set("Location", "/would-be-ready")
				if r.URL.Path == "/would-be-ready" {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			var out, errout bytes.Buffer
			args := []string{"agent", "setup-probe", "health", "--listen", srv.Listener.Addr().String(), "--timeout", "3s"}
			if code := Run(args, &out, &errout); code != tt.code || out.Len() != 0 || errout.Len() != 0 || calls.Load() != 1 {
				t.Fatalf("health: exit %d, want %d, stdout %q, stderr %q, requests %d", code, tt.code, &out, &errout, calls.Load())
			}
		})
	}

	for _, tt := range []struct{ name, listen, timeout string }{
		{"host name", "localhost:7710", "1s"},
		{"wildcard", "0.0.0.0:7710", "1s"},
		{"unbracketed IPv6", "::1:7710", "1s"},
		{"missing port", "127.0.0.1", "1s"},
		{"invalid duration", "127.0.0.1:7710", "3"},
		{"zero duration", "127.0.0.1:7710", "0s"},
		{"negative duration", "127.0.0.1:7710", "-1s"},
		{"long duration", "127.0.0.1:7710", "3001ms"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out, errout bytes.Buffer
			args := []string{"agent", "setup-probe", "health", "--listen", tt.listen, "--timeout", tt.timeout}
			if code := Run(args, &out, &errout); code != 2 || out.Len() != 0 {
				t.Fatalf("invalid health arguments: exit %d, stdout %q, stderr %q", code, &out, &errout)
			}
		})
	}

	t.Run("request deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			dialed := false
			dial := func(context.Context, string, string) (net.Conn, error) {
				dialed = true
				return client, nil
			}
			const budget = 750 * time.Millisecond
			start := time.Now()
			result := monitor.ProbePeer(t.Context(), "http://127.0.0.1:7710", budget, dial)
			synctest.Wait()
			if elapsed := time.Since(start); !dialed || elapsed != budget || result.State != monitor.Critical || result.Detail != "silent: timeout" {
				t.Fatalf("blocked health request: dialed %t, elapsed %s, result %+v", dialed, elapsed, result)
			}
		})
	})
}

func TestAgentSetupProbeDoctor(t *testing.T) {
	const token = "setup-test-token"
	const reply = `{"checks":[{"name":"docker","state":"ok"}]}`
	for _, tt := range []struct {
		name, input, scope string
		status, code       int
		wantOut            string
	}{
		{"LF", token + "\n" + setup.ClusterSecretEnd, "shop/staging", http.StatusOK, 0, reply},
		{"CRLF", token + "\r\n" + setup.ClusterSecretEnd, "shop/staging", http.StatusOK, 0, reply},
		{"missing end marker", token + "\n", "shop/staging", 0, 2, ""},
		{"truncated token without end marker", token[:5], "shop/staging", 0, 2, ""},
		{"empty token", "\n" + setup.ClusterSecretEnd, "shop/staging", 0, 2, ""},
		{"multiline token", token + "\nextra\n" + setup.ClusterSecretEnd, "shop/staging", 0, 2, ""},
		{"oversized token", strings.Repeat("x", 8192) + setup.ClusterSecretEnd, "shop/staging", 0, 2, ""},
		{"invalid scope", token + "\n" + setup.ClusterSecretEnd, "staging", 0, 2, ""},
		{"unauthorized", token + "\n" + setup.ClusterSecretEnd, "shop/staging", http.StatusUnauthorized, 1, ""},
		{"agent error", token + "\n" + setup.ClusterSecretEnd, "shop/staging", http.StatusInternalServerError, 1, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withStdinFile(t, tt.input)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/projects/shop/environments/staging/doctor" ||
					r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("expected a scoped doctor GET using the stdin token")
				}
				status := tt.status
				if status == 0 {
					status = http.StatusBadRequest
				}
				w.WriteHeader(status)
				if status == http.StatusOK {
					io.WriteString(w, reply)
				} else {
					io.WriteString(w, `{"message":"rejected `+token+`"}`)
				}
			}))
			defer srv.Close()

			var out, errout bytes.Buffer
			args := []string{"agent", "setup-probe", "doctor", "--listen", srv.Listener.Addr().String(), "--scope", tt.scope}
			code := Run(args, &out, &errout)
			if strings.Contains(out.String(), token) || strings.Contains(errout.String(), token) {
				t.Fatal("doctor displayed the stdin token")
			}
			var wantCalls int32
			if tt.status != 0 {
				wantCalls = 1
			}
			if code != tt.code || out.String() != tt.wantOut || calls.Load() != wantCalls {
				t.Fatalf("doctor: exit %d, want %d, stdout %q, stderr %q, requests %d, want %d", code, tt.code, &out, &errout, calls.Load(), wantCalls)
			}
			if tt.code == 0 && errout.Len() != 0 {
				t.Errorf("successful doctor wrote stderr: %q", &errout)
			}
			if tt.code == 1 && !strings.Contains(errout.String(), fmt.Sprintf("HTTP %d", tt.status)) {
				t.Errorf("doctor did not report HTTP %d: %q", tt.status, &errout)
			}
		})
	}
}

func TestAgentSetupProbeServers(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/shop/environments/p5/servers" || r.Header.Get("Authorization") != "Bearer probe-token" {
			http.Error(w, "bad request", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[{"name":"api1","node":"current"}]`) //nolint:errcheck // The test reads what the probe writes to stdout.
	}))
	defer srv.Close()

	t.Run("missing end marker makes no request", func(t *testing.T) {
		calls.Store(0)
		withStdin(t, "probe-token\n")
		var out, errout bytes.Buffer
		code := Run([]string{"agent", "setup-probe", "servers", "--listen", srv.Listener.Addr().String(), "--scope", "shop/p5"}, &out, &errout)
		if code != 2 || out.Len() != 0 || calls.Load() != 0 {
			t.Fatalf("unframed servers probe: exit %d, out %q, err %q, calls %d", code, out.String(), errout.String(), calls.Load())
		}
	})

	t.Run("framed token succeeds", func(t *testing.T) {
		calls.Store(0)
		withStdin(t, "probe-token\n"+setup.ClusterSecretEnd)
		var out, errout bytes.Buffer
		code := Run([]string{"agent", "setup-probe", "servers", "--listen", srv.Listener.Addr().String(), "--scope", "shop/p5"}, &out, &errout)
		if code != 0 || errout.Len() != 0 || out.String() != `[{"name":"api1","node":"current"}]` || calls.Load() != 1 {
			t.Fatalf("servers probe: exit %d, out %q, err %q, calls %d", code, out.String(), errout.String(), calls.Load())
		}
	})
}
