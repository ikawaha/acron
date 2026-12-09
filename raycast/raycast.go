// Package raycast holds the extension of acron for Raycast (macOS), in
// TypeScript: the summary of the jobs, read from the daemon over its socket.
// acron raycast imports it into Raycast from these files, so that it comes
// with the binary that go install builds.
package raycast

import "embed"

// Files are the sources of the extension, without node_modules: npm ci
// installs what they need.
//
//go:embed package.json package-lock.json tsconfig.json README.md src assets
var Files embed.FS
