package deploy

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func refuseComposeCleanup(t *testing.T, dir string) error {
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, ".env"))
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Error(err)
		}
	})
	return nil
}
