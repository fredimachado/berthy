package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/metrics"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func fixtureServersTwo() []api.Server {
	return []api.Server{
		{
			Name:         "api1",
			Role:         "worker",
			Agent:        false,
			Address:      "10.0.0.12",
			State:        "ready",
			Availability: "active",
			Tasks:        2,
			Node:         "current",
		},
		{
			Name:         "pg",
			Role:         "manager",
			Agent:        true,
			Address:      "10.0.0.11",
			State:        "ready",
			Availability: "active",
			Tasks:        1,
			Node:         "agent",
		},
	}
}

func checkExactSize(t *testing.T, view string, w, h int) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) != h {
		t.Errorf("got %d lines, want %d", len(lines), h)
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got != w {
			t.Errorf("line %d is %d cells wide, want %d: %q", i, got, w, line)
		}
	}
}

func TestServersTwoGolden(t *testing.T) {
	m := loadedModel(t, 120, 40)
	t.Cleanup(m.shutdown)
	keys(m, "3")
	send(m, serversMsg{rows: fixtureServersTwo()})
	gen := m.server.gen
	var samples []metrics.Sample
	for i := range 30 {
		samples = append(samples, fixtureSample(testNow.Add(time.Duration(i-30)*10*time.Second), float64(10+(i*7)%80)))
	}
	send(m,
		statsSeedMsg{gen: gen, samples: samples},
		dfMsg{dfInfo: fixtureDF(), gen: gen},
		batchMsg{kind: "stats", gen: gen, closed: true, msgs: []tea.Msg{
			streamStateMsg{gen: gen, kind: "stats", state: streamLive},
			statsMsg{gen: gen, sample: fixtureSample(testNow, 64)},
		}},
	)
	out := plain(m)
	checkExactSize(t, out, 120, 40)
	if strings.Contains(strings.ToLower(out), "drain") {
		t.Fatalf("server tab must not expose a drain action:\n%s", out)
	}
	golden(t, "servers-two", out)

	for _, sz := range []struct{ w, h int }{{80, 24}, {60, 14}} {
		checkExactSize(t, plain(resized(m, sz.w, sz.h)), sz.w, sz.h)
	}
}

func TestServerTabSelectSwitchesStatsQuery(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	record := func(path, rawQuery string) {
		mu.Lock()
		queries = append(queries, path+"?"+rawQuery)
		mu.Unlock()
	}
	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}

	sampleFor := func(server string) metrics.Sample {
		cpu := 64.0
		if server == "api1" {
			cpu = 25.0
		}
		return fixtureSample(testNow, cpu)
	}

	serversJSON, err := json.Marshal(fixtureServersTwo())
	if err != nil {
		t.Fatal(err)
	}
	dfJSON, err := json.Marshal(fixtureDF())
	if err != nil {
		t.Fatal(err)
	}

	api1Watch := make(chan struct{}, 1)
	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/servers": func(w http.ResponseWriter, r *http.Request) {
			record("servers", r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(serversJSON)
		},
		"/v1/projects/demo/environments/prod/df": func(w http.ResponseWriter, r *http.Request) {
			record("df", r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(dfJSON)
		},
		"/v1/projects/demo/environments/prod/stats": func(w http.ResponseWriter, r *http.Request) {
			record("stats", r.URL.RawQuery)
			srv := r.URL.Query().Get("server")
			sm := sampleFor(srv)
			if r.URL.Query().Get("watch") == "1" {
				if srv == "api1" {
					select {
					case api1Watch <- struct{}{}:
					default:
					}
				}
				b, mErr := json.Marshal(sm)
				if mErr != nil {
					http.Error(w, "marshal", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: stats\ndata: %s\n\n", b)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			b, mErr := json.Marshal([]metrics.Sample{sm})
			if mErr != nil {
				http.Error(w, "marshal", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		},
	})

	m := NewModel(c, "prod", func() time.Time { return testNow })
	t.Cleanup(m.shutdown)
	m.noAnim = true
	send(m, tea.WindowSizeMsg{Width: 120, Height: 40}, appsMsg{apps: fixtureApps()})

	driveUntil := func(cmd tea.Cmd, done func(string) bool, desc string) {
		t.Helper()
		watchdog := time.NewTimer(5 * time.Second)
		defer watchdog.Stop()
		pending := []tea.Cmd{cmd}
		for !done(plain(m)) {
			if len(pending) == 0 {
				t.Fatalf("did not reach %s:\n%s", desc, plain(m))
			}
			var next []tea.Cmd
			for _, p := range pending {
				for _, msg := range expand(t, p, watchdog.C) {
					if _, tick := msg.(spinner.TickMsg); tick {
						continue
					}
					if _, nc := m.Update(msg); nc != nil {
						next = append(next, nc)
					}
				}
			}
			pending = next
		}
	}

	_, cmd := m.Update(keypress("3"))
	driveUntil(cmd, func(out string) bool {
		return strings.Contains(out, "api1") && strings.Contains(out, "pg") && strings.Contains(out, "64%")
	}, "initial two-server view for pg")

	if strings.Contains(strings.ToLower(plain(m)), "drain") {
		t.Fatalf("server tab must not expose a drain action:\n%s", plain(m))
	}

	// Move cursor up from pg (row 1) to api1 (row 0) and confirm stats?server=api1 and df?server=api1 are used.
	_, cmd = m.Update(keypress("up"))
	driveUntil(cmd, func(out string) bool {
		return strings.Contains(out, "Host · api1") && strings.Contains(out, "25%")
	}, "selected api1 meters")

	select {
	case <-api1Watch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for request %q in %v", "stats?watch=1&server=api1", snapshot())
	}

	got := snapshot()
	for _, want := range []string{
		"servers?",
		"stats?since=10m&server=api1",
		"stats?watch=1&server=api1",
		"df?server=api1",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing request %q in %v", want, got)
		}
	}
	checkExactSize(t, plain(m), 120, 40)
}

func TestServerTabInitialMultiServerDropsRemoteContainers(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	record := func(path, rawQuery string) {
		mu.Lock()
		queries = append(queries, path+"?"+rawQuery)
		mu.Unlock()
	}
	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}

	pgCtr := metrics.Container{ID: "pgonly111111aaaa", Server: "pg", MemoryUsage: 64 << 20}
	apiCtr := metrics.Container{ID: "workonly2222bbbb", Server: "api1", MemoryUsage: 32 << 20}
	sampleFor := func(server string) metrics.Sample {
		s := fixtureSample(testNow, 40)
		switch server {
		case "pg":
			s.Containers = []metrics.Container{pgCtr}
		case "api1":
			s.Containers = []metrics.Container{apiCtr}
		default:
			// Unscoped aggregate stream includes remote containers via withServers.
			s.Containers = []metrics.Container{pgCtr, apiCtr}
		}
		return s
	}

	serversJSON, err := json.Marshal(fixtureServersTwo())
	if err != nil {
		t.Fatal(err)
	}
	dfJSON, err := json.Marshal(fixtureDF())
	if err != nil {
		t.Fatal(err)
	}

	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/servers": func(w http.ResponseWriter, r *http.Request) {
			record("servers", r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(serversJSON)
		},
		"/v1/projects/demo/environments/prod/df": func(w http.ResponseWriter, r *http.Request) {
			record("df", r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(dfJSON)
		},
		"/v1/projects/demo/environments/prod/stats": func(w http.ResponseWriter, r *http.Request) {
			record("stats", r.URL.RawQuery)
			sm := sampleFor(r.URL.Query().Get("server"))
			if r.URL.Query().Get("watch") == "1" {
				b, mErr := json.Marshal(sm)
				if mErr != nil {
					http.Error(w, "marshal", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: stats\ndata: %s\n\n", b)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			b, mErr := json.Marshal([]metrics.Sample{sm})
			if mErr != nil {
				http.Error(w, "marshal", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		},
	})

	m := NewModel(c, "prod", func() time.Time { return testNow })
	t.Cleanup(m.shutdown)
	m.noAnim = true
	send(m, tea.WindowSizeMsg{Width: 120, Height: 40}, appsMsg{apps: fixtureApps()})

	watchdog := time.NewTimer(5 * time.Second)
	defer watchdog.Stop()
	_, cmd := m.Update(keypress("3"))
	pending := []tea.Cmd{cmd}
	for {
		out := plain(m)
		if strings.Contains(out, "Host · pg") && strings.Contains(out, "pgonly111111") && m.server.live {
			break
		}
		if len(pending) == 0 {
			t.Fatalf("did not reach live pg view:\n%s", out)
		}
		var next []tea.Cmd
		for _, p := range pending {
			for _, msg := range expand(t, p, watchdog.C) {
				if _, tick := msg.(spinner.TickMsg); tick {
					continue
				}
				if _, nc := m.Update(msg); nc != nil {
					next = append(next, nc)
				}
			}
		}
		pending = next
	}

	out := plain(m)
	if strings.Contains(out, "workonly2222") {
		t.Fatalf("initial agent Server tab showed worker-only remote container:\n%s", out)
	}
	got := snapshot()
	if !slices.Contains(got, "stats?watch=1&server=pg") {
		t.Fatalf("expected stats stream restarted with server=pg, got queries %v", got)
	}
}

func TestStaleServerResponseDoesNotAffectCurrentServer(t *testing.T) {
	t.Run("stale df failure carries generation and leaves current server untouched", func(t *testing.T) {
		c, _ := agentServer(t, map[string]http.HandlerFunc{
			"/v1/projects/demo/environments/prod/df": func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"message":"api1 df failed"}`, http.StatusBadGateway)
			},
		})
		m := loadedModel(t, 120, 40)
		t.Cleanup(m.shutdown)
		keys(m, "3")
		send(m, serversMsg{rows: fixtureServersTwo()})
		// Select api1 (genA), then switch back to pg (genB).
		keys(m, "up")
		genA := m.server.gen
		keys(m, "down")
		genB := m.server.gen
		if genA == genB {
			t.Fatalf("expected different generations after server switch, both %d", genA)
		}

		// B's df succeeds.
		send(m, dfMsg{dfInfo: fixtureDF(), gen: genB})
		if m.status.errs["df"] != "" {
			t.Fatalf("unexpected df error after B succeeded: %q", m.status.errs["df"])
		}

		// Execute a real failing fetchDFFor for genA and deliver its message.
		staleMsg := c.fetchDFFor("api1", genA)()
		send(m, staleMsg)
		if m.status.errs["df"] != "" {
			t.Fatalf("stale df failure from genA polluted genB status: %q", m.status.errs["df"])
		}

		// A stale network failure must not clear genB's inflight marker or mark agent unreachable.
		m.status.inflight["df"] = true
		staleNet, ok := staleMsg.(errMsg)
		if !ok {
			t.Fatalf("fetchDFFor error = %T, want errMsg", staleMsg)
		}
		staleNet.network = true
		send(m, staleNet)
		if !m.status.inflight["df"] || m.status.unreachable {
			t.Fatalf("stale df network failure altered genB state: inflight=%v unreachable=%v", m.status.inflight["df"], m.status.unreachable)
		}
	})

	t.Run("stale df success does not clear current server error or inflight", func(t *testing.T) {
		m := loadedModel(t, 120, 40)
		t.Cleanup(m.shutdown)
		keys(m, "3")
		send(m, serversMsg{rows: fixtureServersTwo()})
		keys(m, "up")
		genA := m.server.gen
		keys(m, "down")

		send(m, errMsg{src: "df", text: "pg df failed"})
		m.status.inflight["df"] = true
		if m.status.errs["df"] != "pg df failed" {
			t.Fatalf("setup error missing: %q", m.status.errs["df"])
		}

		send(m, dfMsg{dfInfo: fixtureDF(), gen: genA})
		if m.status.errs["df"] != "pg df failed" {
			t.Fatalf("stale df success cleared genB error: %q", m.status.errs["df"])
		}
		if !m.status.inflight["df"] {
			t.Fatal("stale df success cleared genB inflight marker")
		}
		if m.server.df != nil {
			t.Fatal("stale df success overwrote genB df data")
		}
	})

	t.Run("stale stats seed failure and success leave current server untouched", func(t *testing.T) {
		c, _ := agentServer(t, map[string]http.HandlerFunc{
			"/v1/projects/demo/environments/prod/stats": func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"message":"api1 stats failed"}`, http.StatusBadGateway)
			},
		})
		m := loadedModel(t, 120, 40)
		t.Cleanup(m.shutdown)
		keys(m, "3")
		send(m, serversMsg{rows: fixtureServersTwo()})
		keys(m, "up")
		genA := m.server.gen
		keys(m, "down")
		genB := m.server.gen
		_ = genB

		m.status.inflight["stats"] = true
		staleMsg := c.fetchStatsSeedFor("api1", genA)()
		if e, ok := staleMsg.(errMsg); ok {
			e.network = true
			staleMsg = e
		}
		send(m, staleMsg)
		if !m.status.inflight["stats"] || m.status.unreachable {
			t.Fatalf("stale stats failure altered genB state: inflight=%v unreachable=%v", m.status.inflight["stats"], m.status.unreachable)
		}

		send(m, statsSeedMsg{gen: genA, samples: []metrics.Sample{fixtureSample(testNow, 99)}})
		if !m.status.inflight["stats"] || len(m.server.samples) != 0 {
			t.Fatalf("stale stats seed altered genB state: inflight=%v samples=%d", m.status.inflight["stats"], len(m.server.samples))
		}
	})
}

func TestOptionalServersFailureLeavesConnectionStatusAndListAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  errMsg
	}{
		{"transport failure", errMsg{src: "servers", text: "agent unreachable", network: true}},
		{"HTTP refusal", errMsg{src: "servers", text: "agent returned HTTP 503"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := loadedModel(t, 120, 40)
			t.Cleanup(m.shutdown)
			keys(m, "3")
			send(m, serversMsg{rows: fixtureServersTwo()})
			m.status.inflight["servers"] = true

			send(m, tc.err)
			if m.status.inflight["servers"] {
				t.Fatal("optional servers failure left request inflight")
			}
			if m.status.unreachable || m.status.failures != 0 {
				t.Fatalf("optional servers failure changed connection status: unreachable=%v failures=%d", m.status.unreachable, m.status.failures)
			}
			if m.status.errs["servers"] != "" {
				t.Fatalf("optional servers failure recorded status error: %q", m.status.errs["servers"])
			}
			if len(m.server.servers) != 2 {
				t.Fatalf("optional servers failure lost previous server list: %+v", m.server.servers)
			}
		})
	}
}

func TestLeavingServerTabRetiresInflightStatsAndDF(t *testing.T) {
	m := loadedModel(t, 120, 40)
	t.Cleanup(m.shutdown)
	m.status.inflight = map[string]bool{}

	// Open Server tab and let the optional servers list complete, leaving df and stats in flight.
	keys(m, "3")
	send(m, serversMsg{rows: fixtureServersTwo()})
	if !m.status.inflight["stats"] || !m.status.inflight["df"] || !m.status.busy() {
		t.Fatalf("expected stats and df inflight on Server tab, got %v", m.status.inflight)
	}
	staleGen := m.server.gen

	// Switch away to Apps tab while df and stats are still in flight.
	keys(m, "1")
	if m.status.inflight["stats"] || m.status.inflight["df"] || m.status.busy() {
		t.Fatalf("leaving Server tab left inflight requests spinning: %v", m.status.inflight)
	}

	// Late replies from the retired generation must remain discarded without re-marking busy.
	send(m, dfMsg{gen: staleGen, dfInfo: dfInfo{}})
	send(m, statsSeedMsg{gen: staleGen, samples: []metrics.Sample{fixtureSample(testNow, 42)}})
	send(m, errMsg{src: "df", gen: staleGen, text: "late df error", network: true})
	if m.status.busy() || m.status.unreachable {
		t.Fatalf("stale replies after leaving Server tab altered status: inflight=%v unreachable=%v", m.status.inflight, m.status.unreachable)
	}
}
