//go:build !windows

package robustio

// ephemeral tells whether err may go away by itself: elsewhere than on
// Windows, a file open elsewhere is replaced and read as usual.
func ephemeral(error) bool { return false }
