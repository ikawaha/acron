//go:build !unix && !windows

package main

// lockHome does nothing here: on Windows the daemon does not start while
// another process listens on its TCP address.
func lockHome(string) (func(), error) { return func() {}, nil }
