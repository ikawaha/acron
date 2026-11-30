//go:build !windows && !darwin && !linux

package main

import (
	"fmt"
	"runtime"

	"github.com/ikawaha/acron/internal/config"
)

func newServiceManager(*config.Config) (serviceManager, error) {
	return nil, fmt.Errorf("acron cannot register the daemon with the service manager of %s; run acron daemon from your own", runtime.GOOS)
}
