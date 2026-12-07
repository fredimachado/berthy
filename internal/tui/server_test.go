package tui

import (
	"math"
	"strings"
	"testing"
	"time"

	"kedgr/internal/metrics"

	"github.com/charmbracelet/x/ansi"
)

const (
	hostLoadLine    = "Load    0.50  0.40  0.30  (1m 5m 15m)"
	hostNetworkLine = "Network ↓ 0 B/s  ↑ 0 B/s   disk r 0 B/s  w 0 B/s"
)

func renderHostLines(samples ...metrics.Sample) []string {
	st := newStyles(newPalette(true))
	server := newServerModel(st)
	server.addSamples(st, samples)
	lines := server.hostLines(st, 62, false)
	for i, line := range lines {
		lines[i] = strings.TrimRight(ansi.Strip(line), " ")
	}
	return lines
}

func TestHostLinesShowTemperatureCoresAndUptime(t *testing.T) {
	first := fixtureSample(testNow.Add(-10*time.Second), 50)
	first.Host.CPUTempCelsius, first.Host.CPUCount, first.Host.UptimeSeconds = f64(30), u64(2), u64(120)
	last := fixtureSample(testNow, 64)
	last.Host.CPUTempCelsius, last.Host.CPUCount, last.Host.UptimeSeconds = f64(48.3), u64(4), u64(277200)
	lines := renderHostLines(first, last)
	if !strings.HasSuffix(lines[0], "48°C") {
		t.Errorf("CPU line = %q, want suffix 48°C", lines[0])
	}
	if want := hostLoadLine + " · 4 cores"; lines[4] != want {
		t.Errorf("Load line = %q, want %q", lines[4], want)
	}
	if len(lines) != 7 || lines[5] != hostNetworkLine || lines[6] != "Uptime  3d" {
		t.Errorf("want Network followed by Uptime, got %q", lines[5:])
	}
}

func TestHostLinesLeaveOutAbsentFacts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		facts     metrics.Host
		cpuSuffix string
		load      string
		uptime    string
		oneSample bool
		noLoad    bool
	}{
		{name: "all absent", cpuSuffix: " 64%", load: hostLoadLine},
		{name: "temperature only", facts: metrics.Host{CPUTempCelsius: f64(48.3)}, cpuSuffix: " 64% 48°C", load: hostLoadLine},
		{name: "cores only", facts: metrics.Host{CPUCount: u64(4)}, cpuSuffix: " 64%", load: hostLoadLine + " · 4 cores"},
		{name: "uptime only", facts: metrics.Host{UptimeSeconds: u64(277200)}, cpuSuffix: " 64%", load: hostLoadLine, uptime: "Uptime  3d"},
		{name: "one core", facts: metrics.Host{CPUCount: u64(1)}, cpuSuffix: " 64%", load: hostLoadLine + " · 1 core"},
		{name: "cores without load", facts: metrics.Host{CPUCount: u64(4)}, cpuSuffix: " 64%", load: "Load    n/a · 4 cores", noLoad: true},
		{name: "one sample", facts: metrics.Host{UptimeSeconds: u64(277200)}, cpuSuffix: " 64%", load: hostLoadLine, uptime: "Uptime  3d", oneSample: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := fixtureSample(testNow, 64)
			last.Host.CPUTempCelsius = tc.facts.CPUTempCelsius
			last.Host.CPUCount = tc.facts.CPUCount
			last.Host.UptimeSeconds = tc.facts.UptimeSeconds
			if tc.noLoad {
				last.Host.Load = nil
			}
			samples := []metrics.Sample{last}
			if !tc.oneSample {
				first := fixtureSample(testNow.Add(-10*time.Second), 50)
				first.Host.CPUTempCelsius, first.Host.CPUCount, first.Host.UptimeSeconds = nil, nil, nil
				samples = []metrics.Sample{first, last}
			}
			lines := renderHostLines(samples...)
			wantTail := []string{tc.load}
			if !tc.oneSample {
				wantTail = append(wantTail, hostNetworkLine)
			}
			if tc.uptime != "" {
				wantTail = append(wantTail, tc.uptime)
			}
			if want := 4 + len(wantTail); len(lines) != want {
				t.Errorf("host line count = %d, want %d", len(lines), want)
			}
			if got := strings.Join(lines[4:], "\n"); got != strings.Join(wantTail, "\n") {
				t.Errorf("lines after Swap = %q, want %q", lines[4:], wantTail)
			}
			if !strings.HasSuffix(lines[0], tc.cpuSuffix) {
				t.Errorf("CPU line = %q, want suffix %q", lines[0], tc.cpuSuffix)
			}
			screen := strings.Join(lines, "\n")
			for _, part := range []struct {
				text string
				want bool
			}{
				{"°C", tc.facts.CPUTempCelsius != nil},
				{"core", tc.facts.CPUCount != nil},
				{"Uptime", tc.facts.UptimeSeconds != nil},
			} {
				if strings.Contains(screen, part.text) != part.want {
					t.Errorf("presence of %q = %t, want %t", part.text, !part.want, part.want)
				}
			}
		})
	}
}

func TestHostLinesClampUptime(t *testing.T) {
	sample := fixtureSample(testNow, 64)
	sample.Host.CPUTempCelsius, sample.Host.CPUCount, sample.Host.UptimeSeconds = nil, nil, u64(math.MaxUint64)
	lines := renderHostLines(sample)
	value, ok := strings.CutPrefix(lines[len(lines)-1], "Uptime  ")
	if !ok || value == "" || strings.HasPrefix(value, "-") || value == "0s" {
		t.Errorf("last host line = %q, want positive uptime", lines[len(lines)-1])
	}
}

func TestCPUBarPreservesStyledEmptyTemperatureSlot(t *testing.T) {
	st := newStyles(newPalette(true))
	server := newServerModel(st)
	sample := fixtureSample(testNow, 64)
	sample.Host.CPUTempCelsius = nil
	server.addSamples(st, []metrics.Sample{sample})

	line := server.hostLines(st, 62, false)[0]
	want := st.text.Render(" 64%") + " " + st.muted.Render("")
	if !strings.HasSuffix(line, want) {
		t.Errorf("CPU bar lacks its styled empty numbers slot, want suffix %q", want)
	}
}

func TestCPUTempText(t *testing.T) {
	st := newStyles(newPalette(true))
	muted, warn, err := st.muted.Render("x"), st.warn.Render("x"), st.err.Render("x")
	if muted == warn || muted == err || warn == err {
		t.Fatalf("temperature styles render indistinguishably: %q %q %q", muted, warn, err)
	}
	for _, tc := range []struct {
		celsius float64
		want    string
	}{
		{48, st.muted.Render("48°C")},
		{69.4, st.muted.Render("69°C")},
		{69.5, st.warn.Render("70°C")},
		{84.4, st.warn.Render("84°C")},
		{84.5, st.err.Render("85°C")},
		{101, st.err.Render("101°C")},
	} {
		if got := cpuTempText(st, tc.celsius); got != tc.want {
			t.Errorf("cpuTempText(%g) = %q, want %q", tc.celsius, got, tc.want)
		}
	}
}
