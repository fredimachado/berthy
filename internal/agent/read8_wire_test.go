package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"berthy/internal/metrics"
	"berthy/internal/state"
	"berthy/internal/version"
)

func read8Fixture(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("..", "api", "testdata", name)

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s: got %q want %q", name, got, want)
	}
}

func TestReadResponseWire(t *testing.T) {
	f := newApprovalFixture(t, false, func(c *Config) {
		c.clusterCheckRows = func(context.Context) ([]clusterCheckRow, error) {
			return []clusterCheckRow{{Server: "node", Name: "disk", State: "ok", Detail: "ready", Since: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}, nil
		}
	})
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	normalize := func(s string) string {
		s = strings.ReplaceAll(s, strconv.Quote(host), `"{{HOST}}"`)
		return strings.ReplaceAll(s, strconv.Quote(version.String()), `"{{VERSION}}"`)
	}
	for _, tc := range []struct {
		name      string
		protected bool
		noStore   bool
	}{
		{"read8-agent-unprotected.golden", false, false}, {"read8-agent-protected.golden", true, false}, {"read8-agent-unknown.golden", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.ctrl.Protected = tc.protected
			store := f.ctrl.Store
			if tc.noStore {
				f.ctrl.Store = nil
			}
			w := f.call("GET", "/agent", apReadToken, "")
			f.ctrl.Store = store
			if w.Code != 200 {
				t.Fatalf("agent %d %s", w.Code, w.Body.String())
			}
			read8Fixture(t, tc.name, normalize(w.Body.String()))
		})
	}
	t.Run("configured protection", func(t *testing.T) {
		configured := newApprovalFixture(t, true, nil)
		w := configured.call("GET", "/agent", apReadToken, "")
		if w.Code != 200 {
			t.Fatalf("agent %d %s", w.Code, w.Body.String())
		}
		read8Fixture(t, "read8-agent-configured.golden", normalize(w.Body.String()))
	})
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := f.s.PutCheck(t.Context(), state.CheckState{Name: "disk", State: "ok", Detail: "ready", Since: now}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path string }{{"read8-checks.golden", "/checks"}, {"read8-cluster-checks.golden", "/cluster/checks"}} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.call("GET", tc.path, apReadToken, "")
			if w.Code != 200 {
				t.Fatalf("status %d %s", w.Code, w.Body.String())
			}
			read8Fixture(t, tc.name, w.Body.String())
		})
	}
	t.Run("health", func(t *testing.T) {
		w := httptest.NewRecorder()
		if !serveHealth(w, httptest.NewRequest("GET", "/healthz", nil)) || w.Code != 200 {
			t.Fatalf("health %d", w.Code)
		}
		read8Fixture(t, "read8-health.golden", w.Body.String())
	})
	t.Run("docker disk", func(t *testing.T) {
		var d dockerDisk
		raw := `{"LayersSize":12,"Images":[{"Size":11,"SharedSize":4,"Containers":2}],"Containers":[{"SizeRw":3}],"Volumes":[{"UsageData":{"Size":5,"RefCount":6}}],"BuildCache":[{"Size":7,"InUse":true}]}`
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		read8Fixture(t, "read8-docker-disk.golden", string(b))
	})
	t.Run("alerts", func(t *testing.T) {
		recordRelease(t, f.s, "alert-wire", monitoredManifest(`,"alerts":{"webhook":{"url_secret":"ALERT_WEBHOOK_URL"}}`))
		synctest.Test(t, func(t *testing.T) {
			w := f.call("POST", "/alerts/test", apDeployToken, "")
			if w.Code != 200 {
				t.Fatalf("alerts %d %s", w.Code, w.Body.String())
			}
			read8Fixture(t, "read8-alerts.golden", w.Body.String())
		})
	})
	t.Run("log completion", func(t *testing.T) {
		e := inventoryEngine(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
			case "/containers/json":
				fmt.Fprint(w, `[{"Id":"c1","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"web"}}]`)
			case "/services":
				fmt.Fprint(w, `[]`)
			case "/containers/c1/json":
				fmt.Fprint(w, `{}`)
			case "/containers/c1/logs":
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		h := Handler(Config{Project: "demo", Environment: "lab", Tokens: []Token{{Digest: Digest(apReadToken), Scope: "read"}}}, e)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			r := httptest.NewRequestWithContext(ctx, "GET", "/v1/projects/demo/environments/lab/apps/web/logs?follow=1", nil)
			r.Header.Set("Authorization", "Bearer "+apReadToken)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, r) }()
			defer func() { cancel(); <-done }()
			synctest.Wait()
			select {
			case <-done:
				if w.Code != 200 {
					t.Fatalf("logs %d %s", w.Code, w.Body.String())
				}
				read8Fixture(t, "read8-log-done.golden", w.Body.String())
			default:
				t.Fatal("log stream did not finish")
			}
		})
	})
}

func TestDiskResponseWire(t *testing.T) {
	e := inventoryEngine(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, `{"LayersSize":12,"Images":[{"Size":11,"SharedSize":4,"Containers":2}],"Containers":[{"SizeRw":3}],"Volumes":[{"UsageData":{"Size":5,"RefCount":6}}],"BuildCache":[{"Size":7,"InUse":true}]}`)
	})
	f := newApprovalFixture(t, false, nil)
	f.h = NewDeploymentHandler(f.cfg, e, nil, f.ctrl)
	synctest.Test(t, func(t *testing.T) {
		w := f.call("GET", "/df", apReadToken, "")
		if w.Code != 200 {
			t.Fatalf("df %d %s", w.Code, w.Body.String())
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		var mounts []metrics.Mount
		var hostStatus, hostError string
		if json.Unmarshal(fields["host"], &mounts) != nil || json.Unmarshal(fields["host_status"], &hostStatus) != nil {
			t.Fatal("invalid host disk fields")
		}
		hostErrorRaw, hasError := fields["host_error"]
		if hasError && (json.Unmarshal(hostErrorRaw, &hostError) != nil || hostError == "") {
			t.Fatal("invalid host disk error")
		}
		if runtime.GOOS != "linux" && hostError != "host disk is only available on Linux" {
			t.Fatalf("host disk error %q", hostError)
		}
		wantStatus := "available"
		if len(mounts) == 0 {
			wantStatus = "unavailable"
		} else if hasError {
			wantStatus = "partial"
		}
		if hostStatus != wantStatus {
			t.Fatalf("host status %q want %q", hostStatus, wantStatus)
		}
		got := w.Body.String()
		for _, key := range []string{"host", "host_status", "host_error"} {
			if v, ok := fields[key]; ok {
				got = strings.Replace(got, `"`+key+`":`+string(v), `"`+key+`":{{`+strings.ToUpper(key)+`}}`, 1)
			}
		}
		name := "read8-df.golden"
		if fields["host_error"] != nil {
			name = "read8-df-host-error.golden"
		}
		read8Fixture(t, name, got)
	})
}
