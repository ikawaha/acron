// Package robustio renames and reads files as os.Rename and os.ReadFile do,
// but retries for a while, on Windows, the errors that come and go while
// another process or goroutine has the file open: there, a file that is
// open without FILE_SHARE_DELETE, as os.Open opens it, cannot be replaced
// until it is closed (ERROR_ACCESS_DENIED). It is what cmd/go does in its
// own internal/robustio.
package robustio

import (
	"os"
	"time"
)

// retryFor is how long an operation is retried while its error is one that
// comes and goes.
const retryFor = 2 * time.Second

// Rename is os.Rename, retried while the file at newpath is open elsewhere.
func Rename(oldpath, newpath string) error {
	return retry(func() error { return os.Rename(oldpath, newpath) })
}

// ReadFile is os.ReadFile, retried while the file cannot be opened for a
// while, such as while it is being replaced.
func ReadFile(name string) ([]byte, error) {
	var b []byte
	err := retry(func() (err error) {
		b, err = os.ReadFile(name)
		return err
	})
	return b, err
}

// retry runs f again, waiting longer each time, while its error is
// ephemeral, until retryFor has passed.
func retry(f func() error) error {
	deadline := time.Now().Add(retryFor)
	for wait := time.Millisecond; ; wait = min(2*wait, 100*time.Millisecond) {
		err := f()
		if err == nil || !ephemeral(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(wait)
	}
}
