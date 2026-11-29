//go:build windows

package main

import "testing"

func TestLockHomeWindows(t *testing.T) {
	home := t.TempDir()
	unlock, err := lockHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockHome(home); err == nil {
		t.Error("a second daemon took the lock")
	}
	unlock()
	again, err := lockHome(home)
	if err != nil {
		t.Errorf("after unlock: %v", err)
	} else {
		again()
	}
}
