//go:build !unix && !windows

package main

// lockFile does nothing here.
func lockFile(string) (func(), error) { return func() {}, nil }
