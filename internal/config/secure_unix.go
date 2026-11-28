//go:build unix

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// SecureHome makes sure that only the user reads the data directory and the
// token: it refuses them when another user owns them, and takes away the
// permissions of the others (0700 for the directory, 0600 for the token).
// It returns what it changed. EnsureDirs creates the directory as 0700, but
// one that was there already keeps its permissions.
func (c *Config) SecureHome() ([]string, error) {
	var fixed []string
	for _, f := range []struct {
		path string
		mode fs.FileMode
	}{{c.Home, 0o700}, {c.TokenPath(), 0o600}} {
		fi, err := os.Stat(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fixed, err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			return fixed, fmt.Errorf("%s is owned by another user (uid %d); acron keeps its data and token where only this user can read them", f.path, st.Uid)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(f.path, f.mode); err != nil {
				return fixed, err
			}
			fixed = append(fixed, fmt.Sprintf("%s: %04o -> %04o", f.path, fi.Mode().Perm(), f.mode))
		}
	}
	return fixed, nil
}
