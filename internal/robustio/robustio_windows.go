//go:build windows

package robustio

import (
	"errors"

	"golang.org/x/sys/windows"
)

// ephemeral tells whether err may go away once another holder of the file
// closes it: a file open without FILE_SHARE_DELETE cannot be replaced
// (ERROR_ACCESS_DENIED), and one open without sharing cannot be opened
// (ERROR_SHARING_VIOLATION).
func ephemeral(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
