//go:build unix

package main

import (
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

func newEmulator(cols, rows int) *vt.SafeEmulator {
	em := vt.NewSafeEmulator(cols, rows)
	// vt v0.1.0 accepts margins outside the screen; stale frames can set them after a resize.
	em.RegisterCsiHandler('r', func(params ansi.Params) bool {
		top, _, _ := params.Param(0, 1)
		bottom, _, _ := params.Param(1, em.Emulator.Height())
		return top > em.Emulator.Height() || bottom > em.Emulator.Height()
	})
	em.RegisterCsiHandler('s', func(params ansi.Params) bool {
		left, _, _ := params.Param(0, 1)
		right, _, _ := params.Param(1, em.Emulator.Width())
		return left > em.Emulator.Width() || right > em.Emulator.Width()
	})
	return em
}
