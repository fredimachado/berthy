//go:build windows

package selfupdate

import (
	"fmt"
	"io/fs"
)

func swap(target, temp, old string, _ fs.FileMode) error {
	if err := removeStale(old); err != nil {
		return err
	}
	if err := rename(target, old); err != nil {
		return err
	}
	if err := rename(temp, target); err != nil {
		if rbErr := rename(old, target); rbErr != nil {
			return &Refusal{Text: fmt.Sprintf("the update stopped between two renames: %s is missing and the previous binary is at %s; rename it back by hand", target, old)}
		}
		return err
	}
	return nil
}
