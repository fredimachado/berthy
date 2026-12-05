//go:build !windows

package fsretry

import (
	"os"
	"syscall"
	"testing"
)

func TestRetryDoesNotRetryRenameErrorsOutsideWindows(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM, syscall.EBUSY} {
		t.Run(errno.Error(), func(t *testing.T) {
			err := &os.LinkError{Op: "rename", Old: "source", New: "destination", Err: errno}
			checkRetry(t, 0, err, refused, 1, 0)
		})
	}
}
