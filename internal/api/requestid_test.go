package api

import (
	"strings"
	"testing"
)

func TestValidRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		"0123456789abcdef0123456789abcdef": true,
		"a":                                true,
		"7":                                true,
		"promote-0a1b-2c3d":                true,
		"A.b_c-1":                          true,
		strings.Repeat("a", 128):           true,
		"":                                 false,
		"-release":                         false,
		".a":                               false,
		"_a":                               false,
		"release 42":                       false,
		"a/b":                              false,
		"a\x1b":                            false,
		"a\n":                              false,
		"é":                                false,
		strings.Repeat("a", 129):           false,
	} {
		if got := ValidRequestID(id); got != want {
			t.Errorf("ValidRequestID(%q) = %t, want %t", id, got, want)
		}
	}
}
