//go:build unix

package localsock

import (
	"os"
	"strconv"
)

// currentUser is the uid of this process, as peerUser tells it.
func currentUser() (string, error) { return strconv.Itoa(os.Getuid()), nil }

// restrict lets only the owner use the socket file.
func restrict(path string) error { return os.Chmod(path, 0o600) }
