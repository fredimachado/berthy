//go:build windows

package fsretry

import (
	"errors"

	"golang.org/x/sys/windows"
)

// A handle opened without sharing delete causes access denied when replacing
// a file or renaming its directory, and a sharing violation when moving or
// deleting the held file itself.
func refused(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
