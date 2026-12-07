package metrics

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCPUTemperature(t *testing.T) {
	const hw = "class/hwmon/"
	const zones = "class/thermal/"
	cases := []struct {
		name string
		sys  fstest.MapFS
		want float64
	}{
		{"Raspberry Pi", fstest.MapFS{
			hw + "hwmon0/name":           {Data: []byte("cpu_thermal\n")},
			hw + "hwmon0/temp1_input":    {Data: []byte("45277\n")},
			hw + "hwmon1/name":           {Data: []byte("rpi_volt\n")},
			zones + "thermal_zone0/type": {Data: []byte("cpu-thermal\n")},
			zones + "thermal_zone0/temp": {Data: []byte("46251\n")},
		}, 45.277},
		{"Intel package", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Package id 0\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("52000\n")},
			hw + "hwmon0/temp2_label": {Data: []byte("Core 0\n")},
			hw + "hwmon0/temp2_input": {Data: []byte("55000\n")},
			hw + "hwmon0/temp3_label": {Data: []byte("Core 1\n")},
			hw + "hwmon0/temp3_input": {Data: []byte("41000\n")},
		}, 52},
		{"Intel without package label", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Core 0\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("41000\n")},
			hw + "hwmon0/temp2_label": {Data: []byte("Core 1\n")},
			hw + "hwmon0/temp2_input": {Data: []byte("47000\n")},
		}, 47},
		{"Intel invalid package sensor", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Package id 0\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("garbage\n")},
			hw + "hwmon0/temp2_label": {Data: []byte("Core 0\n")},
			hw + "hwmon0/temp2_input": {Data: []byte("44000\n")},
		}, 44},
		{"two sockets", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Package id 0\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("50000\n")},
			hw + "hwmon1/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon1/temp1_label": {Data: []byte("Package id 1\n")},
			hw + "hwmon1/temp1_input": {Data: []byte("58000\n")},
		}, 58},
		{"AMD prefers Tdie", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("k10temp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Tctl\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("70000\n")},
			hw + "hwmon0/temp2_label": {Data: []byte("Tdie\n")},
			hw + "hwmon0/temp2_input": {Data: []byte("43000\n")},
			hw + "hwmon0/temp3_label": {Data: []byte("Tccd1\n")},
			hw + "hwmon0/temp3_input": {Data: []byte("60000\n")},
		}, 43},
		{"AMD without Tdie", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("k10temp\n")},
			hw + "hwmon0/temp1_label": {Data: []byte("Tctl\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("48000\n")},
			hw + "hwmon0/temp2_label": {Data: []byte("Tccd1\n")},
			hw + "hwmon0/temp2_input": {Data: []byte("60000\n")},
		}, 48},
		{"AMD old kernel", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("k10temp\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("39000\n")},
		}, 39},
		{"hotter unrelated chip", fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("nvme\n")},
			hw + "hwmon0/temp1_input": {Data: []byte("60000\n")},
			hw + "hwmon1/name":        {Data: []byte("coretemp\n")},
			hw + "hwmon1/temp1_input": {Data: []byte("40000\n")},
		}, 40},
		{"x86 package zone", fstest.MapFS{
			zones + "thermal_zone0/type": {Data: []byte("acpitz\n")},
			zones + "thermal_zone0/temp": {Data: []byte("27800\n")},
			zones + "thermal_zone1/type": {Data: []byte("x86_pkg_temp\n")},
			zones + "thermal_zone1/temp": {Data: []byte("49000\n")},
		}, 49},
		{"SoC zone", fstest.MapFS{
			zones + "thermal_zone0/type": {Data: []byte("soc-thermal\n")},
			zones + "thermal_zone0/temp": {Data: []byte("51000\n")},
		}, 51},
		{"empty tree", fstest.MapFS{}, 0},
		{"empty hwmon and cooling devices only", fstest.MapFS{
			"class/hwmon":             {Mode: fs.ModeDir},
			zones + "cooling_device0": {Mode: fs.ModeDir},
		}, 0},
		{"only acpitz", fstest.MapFS{
			hw + "hwmon0/name":           {Data: []byte("acpitz\n")},
			hw + "hwmon0/temp1_input":    {Data: []byte("27800\n")},
			zones + "thermal_zone0/type": {Data: []byte("acpitz\n")},
			zones + "thermal_zone0/temp": {Data: []byte("27800\n")},
		}, 0},
		{"invalid hwmon with good zone", fstest.MapFS{
			hw + "hwmon0/name":           {Data: []byte("cpu_thermal\n")},
			hw + "hwmon0/temp1_input":    {Data: []byte("garbage\n")},
			zones + "thermal_zone0/type": {Data: []byte("cpu-thermal\n")},
			zones + "thermal_zone0/temp": {Data: []byte("46251\n")},
		}, 46.251},
	}
	check := func(name string, sys fstest.MapFS, want float64) {
		t.Run(name, func(t *testing.T) {
			if got, ok := cpuTemperature(sys); got != want || ok != (want > 0) {
				t.Errorf("cpuTemperature = (%v, %t), want (%v, %t)", got, ok, want, want > 0)
			}
		})
	}
	for _, tc := range cases {
		check(tc.name, tc.sys, tc.want)
	}
	for _, tc := range []struct {
		name, input string
		want        float64
	}{
		{"garbage", "garbage\n", 0},
		{"empty input", "", 0},
		{"zero", "0\n", 0},
		{"negative", "-5000\n", 0},
		{"above range", "151000\n", 0},
		{"far above range", "999999\n", 0},
		{"lower boundary", "1000\n", 1},
		{"upper boundary", "150000\n", 150},
	} {
		check(tc.name, fstest.MapFS{
			hw + "hwmon0/name":        {Data: []byte("cpu_thermal\n")},
			hw + "hwmon0/temp1_input": {Data: []byte(tc.input)},
		}, tc.want)
	}
}

type recordingFS struct {
	fs.FS
	opened []string
}

func (r *recordingFS) Open(name string) (fs.File, error) {
	r.opened = append(r.opened, name)
	return r.FS.Open(name)
}

func TestCPUTemperatureReadsOnlyCPUChips(t *testing.T) {
	const nvme = "class/hwmon/hwmon0/"
	const cpu = "class/hwmon/hwmon1/"
	sys := &recordingFS{FS: fstest.MapFS{
		nvme + "name":        {Data: []byte("nvme\n")},
		nvme + "temp1_input": {Data: []byte("60000\n")},
		cpu + "name":         {Data: []byte("coretemp\n")},
		cpu + "temp1_input":  {Data: []byte("40000\n")},
	}}
	if got, ok := cpuTemperature(sys); !ok || got != 40 {
		t.Errorf("cpuTemperature = (%v, %t), want (40, true)", got, ok)
	}
	for _, name := range sys.opened {
		if strings.HasPrefix(name, nvme+"temp") {
			t.Errorf("opened unrelated sensor %s", name)
		}
	}
}

func TestCountCPUs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  uint64
	}{
		{"Raspberry Pi", []string{"cpu  99216 0 133 345 0", "cpu0 23000 0 1 45", "cpu1 25000 0 2 50", "cpu2 26000 0 3 60", "cpu3 25216 0 4 70", "intr 12345"}, 4},
		{"aggregate only", []string{"cpu  99216 0 133 345 0"}, 0},
		{"other counters", []string{"cpufreq 1", "cpux 1", "cpu 1", "cpu0x 1", "cpu+1 1"}, 0},
		{"multi-digit indices", []string{"cpu10 100 0 1 20", "cpu127 300 0 2 30"}, 2},
		{"no lines", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := countCPUs(tc.lines); got != tc.want {
				t.Errorf("countCPUs = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestParseUptime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lines   []string
		want    uint64
		wantErr bool
	}{
		{"fractional seconds", []string{"15599.38 60646.30"}, 15599, false},
		{"less than one second", []string{"0.04 0.00"}, 0, false},
		{"no lines", nil, 0, true},
		{"empty first line", []string{"", "15599.38 60646.30"}, 0, true},
		{"garbage", []string{"abc 1"}, 0, true},
		{"negative", []string{"-5 1"}, 0, true},
		{"NaN", []string{"NaN 1"}, 0, true},
		{"infinite", []string{"+Inf 1"}, 0, true},
		{"out of range", []string{"1e30 1"}, 0, true},
		{"one past uint64", []string{"18446744073709551616 1"}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseUptime(tc.lines)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("parseUptime = (%d, %v), want %d with error=%t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestHostJSONLeavesOutAbsentFacts(t *testing.T) {
	temp, count, uptime := 48.5, uint64(4), uint64(15599)
	want := map[string]float64{"cpu_temp_celsius": temp, "cpu_count": float64(count), "uptime_seconds": float64(uptime)}
	for _, tc := range []struct {
		name     string
		host     Host
		hasFacts bool
	}{
		{"absent", Host{}, false},
		{"present", Host{CPUTempCelsius: &temp, CPUCount: &count, UptimeSeconds: &uptime}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.host)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			for key, value := range want {
				got, ok := fields[key]
				if tc.hasFacts && got != value {
					t.Errorf("%s = %v, want %v", key, got, value)
				}
				if !tc.hasFacts && ok {
					t.Errorf("unexpected %s = %v", key, got)
				}
			}
		})
	}
}
