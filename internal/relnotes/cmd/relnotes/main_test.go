package main

import "testing"

func TestPreviousTag(t *testing.T) {
	tags := []string{"v0.9.1", "v0.10.0-rc.10", "v0.10.0", "v0.10.0-rc.2", "v0.11.0", "vother", "9.0.0"}
	for _, tc := range []struct {
		current string
		want    string
	}{
		{"v0.10.0", "v0.10.0-rc.10"},
		{"v0.10.0-rc.10", "v0.10.0-rc.2"},
		{"v0.9.1", ""},
		{"", "v0.11.0"},
	} {
		if got := previousTag(tags, tc.current); got != tc.want {
			t.Errorf("previousTag(tags, %q) = %q, want %q", tc.current, got, tc.want)
		}
	}
}
