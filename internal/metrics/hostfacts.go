package metrics

import (
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"
)

var cpuChipLabels = map[string][]string{
	"coretemp":    {"Package id"},
	"k10temp":     {"Tdie", "Tctl"},
	"cpu_thermal": nil,
	"soc_thermal": nil,
}

// cpuTemperature returns the CPU temperature in degrees Celsius from sys, a file tree rooted at /sys.
// ok is false when the host has no usable CPU sensor.
func cpuTemperature(sys fs.FS) (celsius float64, ok bool) {
	hottest := hwmonTemperature(sys)
	if hottest == 0 {
		hottest = thermalZoneTemperature(sys)
	}
	return float64(hottest) / 1000, hottest > 0
}

func hwmonTemperature(sys fs.FS) int64 {
	// The hwmon directories in /sys/class/hwmon are symlinks.
	names, err := fs.Glob(sys, "class/hwmon/hwmon*/name")
	if err != nil {
		return 0
	}
	var hottest int64
	for _, name := range names {
		prefixes, ok := cpuChipLabels[readSysText(sys, name)]
		if !ok {
			continue
		}
		chip := strings.TrimSuffix(name, "name")
		hottest = max(hottest, chipTemperature(sys, chip, prefixes))
	}
	return hottest
}

func chipTemperature(sys fs.FS, chip string, prefixes []string) int64 {
	inputs, err := fs.Glob(sys, chip+"temp*_input")
	if err != nil {
		return 0
	}
	var hottest int64
	bestRank := len(prefixes)
	for _, input := range inputs {
		sensor := strings.TrimSuffix(input, "_input")
		if !decimalDigits(strings.TrimPrefix(sensor, chip+"temp")) {
			continue
		}
		temp := readMillidegrees(sys, input)
		if temp == 0 {
			continue
		}
		rank := len(prefixes)
		if rank > 0 {
			label := readSysText(sys, sensor+"_label")
			for i, prefix := range prefixes {
				if strings.HasPrefix(label, prefix) {
					rank = i
					break
				}
			}
		}
		if rank < bestRank {
			bestRank, hottest = rank, temp
		} else if rank == bestRank {
			hottest = max(hottest, temp)
		}
	}
	return hottest
}

func thermalZoneTemperature(sys fs.FS) int64 {
	types, err := fs.Glob(sys, "class/thermal/thermal_zone*/type")
	if err != nil {
		return 0
	}
	var hottest int64
	for _, zoneType := range types {
		switch readSysText(sys, zoneType) {
		case "cpu-thermal", "soc-thermal", "x86_pkg_temp":
			hottest = max(hottest, readMillidegrees(sys, strings.TrimSuffix(zoneType, "type")+"temp"))
		}
	}
	return hottest
}

func readSysText(sys fs.FS, name string) string {
	data, err := fs.ReadFile(sys, name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readMillidegrees(sys fs.FS, name string) int64 {
	n, err := strconv.ParseInt(readSysText(sys, name), 10, 64)
	if err != nil || n < 1000 || n > 150000 {
		return 0
	}
	return n
}

func decimalDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// countCPUs counts per-CPU lines in /proc/stat.
func countCPUs(lines []string) uint64 {
	var count uint64
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if index, ok := strings.CutPrefix(fields[0], "cpu"); ok && decimalDigits(index) {
			count++
		}
	}
	return count
}

// parseUptime returns the whole seconds since boot from the lines of /proc/uptime.
func parseUptime(lines []string) (uint64, error) {
	if len(lines) == 0 {
		return 0, fmt.Errorf("missing uptime")
	}
	fields := strings.Fields(lines[0])
	if len(fields) == 0 {
		return 0, fmt.Errorf("missing uptime")
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	// The first unrepresentable uint64 is exactly representable as a float64.
	if err != nil || math.IsNaN(seconds) || seconds < 0 || seconds >= 1<<64 {
		return 0, fmt.Errorf("invalid uptime")
	}
	return uint64(seconds), nil
}
