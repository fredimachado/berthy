// Package fsretry retries file system calls that Windows can refuse while
// another program, such as an antivirus scanner, holds a file open.
// On other systems each call runs once.
package fsretry

import (
	"os"
	"time"
)

// Rename is os.Rename, tried again on Windows while it is refused.
func Rename(oldpath, newpath string) error {
	return retry(func() error { return os.Rename(oldpath, newpath) }, refused)
}

// Remove is os.Remove, tried again on Windows while it is refused.
func Remove(path string) error {
	return retry(func() error { return os.Remove(path) }, refused)
}

// RemoveAll is os.RemoveAll, tried again on Windows while it is refused.
func RemoveAll(path string) error {
	return retry(func() error { return os.RemoveAll(path) }, refused)
}

// Holds measured on Windows lasted from under 2 ms to more than 20 ms.
// Report a refusal that outlasts this pause budget.
const budget = 2 * time.Second

const maxPause = 100 * time.Millisecond

func retry(op func() error, refused func(error) bool) error {
	err := op()
	// Bound the loop by the sum of the pauses so it ends regardless of the clock.
	for waited, pause := time.Duration(0), time.Millisecond; err != nil && refused(err) && waited < budget; pause = min(2*pause, maxPause) {
		pause = min(pause, budget-waited)
		time.Sleep(pause)
		waited += pause
		err = op()
	}
	return err
}
