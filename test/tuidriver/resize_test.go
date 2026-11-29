//go:build unix

package main

import (
	"testing"
)

func TestResizeStaleScrollRegion(t *testing.T) {
	em := newEmulator(1000, 40)
	_, _ = em.Write([]byte("\x1b[1;36r"))
	em.Resize(80, 24)
	// The old frame can arrive in pieces after the resize.
	for _, part := range []string{"\x1b[1;", "36r\x1b[1;1H\x1bM", "OK"} {
		_, _ = em.Write([]byte(part))
	}
	if got := em.CellAt(0, 0).Content; got != "O" {
		t.Fatalf("first cell = %q, want O", got)
	}
}

func TestEmulatorMargins(t *testing.T) {
	em := newEmulator(80, 24)
	// A valid region scrolls only its own lines.
	_, _ = em.Write([]byte("\x1b[1;1HA\x1b[2;1HB\x1b[3;1HC\x1b[2;3r\x1b[2;1H\x1bM"))
	for row, want := range []string{"A", " ", "B"} {
		cell := em.CellAt(0, row)
		got := ""
		if cell != nil {
			got = cell.Content
		}
		if got != want {
			t.Fatalf("row %d = %q, want %q", row+1, got, want)
		}
	}
	// An old horizontal margin must not extend a scroll beyond the new width.
	_, _ = em.Write([]byte("\x1b[?69h\x1b[1;1000s\x1b[2;1H\x1bM"))
}
