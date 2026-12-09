//go:build !darwin

package main

import (
	"errors"

	"github.com/ikawaha/acron/internal/config"
)

// cmdRaycast imports the extension of acron into Raycast: on macOS only.
func cmdRaycast(*config.Config, []string) error {
	return errors.New("the extension of acron for Raycast is for macOS only")
}

// offerRaycast offers the extension of Raycast after acron install: on
// macOS only.
func offerRaycast(*config.Config) {}
