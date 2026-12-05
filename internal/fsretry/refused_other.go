//go:build !windows

package fsretry

func refused(error) bool { return false }
