#!/bin/sh
# Builds build/acron.app: the app of acron on Wails, for macOS. Signed ad
# hoc, for this Mac only. The daemon is not in it: install it with
# `go install ./cmd/acron && acron install && acron start`.
set -eu

cd "$(dirname "$0")"
app="build/acron.app"

# The oldest macOS the app runs on: that of the Go runtime (Go 1.27 runs on
# macOS 13). It is also LSMinimumSystemVersion in Info.plist; change both
# together. The compiler and the linker are given it, and the linker is told
# not to warn of -lobjc, which go adds once for each package with
# Objective-C (as in the desktop app of ebira).
macos=13.0
export MACOSX_DEPLOYMENT_TARGET="$macos"
export CGO_CFLAGS="-O2 -g -mmacosx-version-min=$macos"
test "$(plutil -extract LSMinimumSystemVersion raw Info.plist)" = "$macos" # Info.plist differs

rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp Info.plist "$app/Contents/"
go build -ldflags "-extldflags '-mmacosx-version-min=$macos -Wl,-no_warn_duplicate_libraries'" -o "$app/Contents/MacOS/acron-app" .

# The icon of the app, from icon.png (1024 pixels square) when there is one,
# at the sizes of an icon of macOS. Without it, the app has no icon of its own.
if [ -f icon.png ]; then
	icons=$(mktemp -d)
	trap 'rm -rf "$icons"' EXIT
	mkdir "$icons/icon.iconset"
	for size in 16 32 128 256 512; do
		sips -s format png -Z "$size" icon.png --out "$icons/icon.iconset/icon_${size}x${size}.png" >/dev/null
		sips -s format png -Z "$((size * 2))" icon.png --out "$icons/icon.iconset/icon_${size}x${size}@2x.png" >/dev/null
	done
	iconutil -c icns -o "$app/Contents/Resources/icon.icns" "$icons/icon.iconset"
fi

# The version of the app is the one of acron built from the same checkout.
version=$(cd .. && go run ./cmd/acron version 2>/dev/null || true)
short=$(printf '%s\n' "$version" | sed -nE 's/^v([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')
plist="$app/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "${short:-0.0.0}" "$plist"
plutil -replace CFBundleVersion -string "$(git rev-list --count HEAD 2>/dev/null || echo 0)" "$plist"

codesign --force --sign - "$app"
echo "$app"
