#!/bin/sh
# Installs acron on macOS or Linux: builds the acron command with Go (go
# install), registers the daemon as a service of the OS and starts it, or
# restarts it when it runs (the runs going on keep going), and asks whether
# to register acron with Claude Code and, on macOS, whether to install the
# app; acron install asks whether to import the extension of Raycast.
#
#   install.sh [-mcp | -no-mcp] [-app | -no-app] [-no-service] [ref]
#
# Run from curl, or given a ref (a tag, a branch or a commit), it installs
# acron at the ref: the latest release by default, or main while there is
# none. In a checkout, without a ref, it installs the checkout.
#
#   curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh -s -- -no-app main
#
# -mcp registers acron with Claude Code (acron mcp -add) without asking, and
# -no-mcp does not ask. -app builds the app (macOS, Xcode Command Line
# Tools) and installs it in /Applications (~/Applications when that is not
# writable), or over the one installed before, without asking; -no-app does
# not ask. An app installed before is updated unless -no-app is given.
# -no-service installs the command only.
set -eu

module=github.com/ikawaha/acron
repo=https://github.com/ikawaha/acron.git
id=io.github.ikawaha.acron
mcp=ask
app=ask
service=yes
ref=

usage() {
	sed -n '2,22s/^# \{0,1\}//p' "$0" 2>/dev/null || echo "usage: install.sh [-mcp | -no-mcp] [-app | -no-app] [-no-service] [ref]"
}

while [ $# -gt 0 ]; do
	case $1 in
	-mcp) mcp=yes ;;
	-no-mcp) mcp=no ;;
	-app) app=yes ;;
	-no-app) app=no ;;
	-no-service) service=no ;;
	-h | -help | --help)
		usage
		exit 0
		;;
	-*)
		echo "install.sh: unknown flag $1" >&2
		exit 2
		;;
	*) ref=$1 ;;
	esac
	shift
done

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

os=$(uname -s)
case $os in
Darwin | Linux) ;;
*) fail "this installs acron on macOS and Linux; elsewhere, run: go install $module/cmd/acron@latest && acron install && acron start" ;;
esac
command -v go >/dev/null || fail "go is not found; acron is built from its source: install Go from https://go.dev/dl/"

# The questions are asked on the terminal: run from curl, the standard input
# is the script. No command reads it, for the same reason.
tty=
if [ -t 1 ] && (: </dev/tty) 2>/dev/null; then
	tty=yes
fi
ask() {
	[ -n "$tty" ] || return 1
	printf '%s [y/N] ' "$1" >/dev/tty
	answer=
	read -r answer </dev/tty || true
	case $answer in
	[yY]*) return 0 ;;
	esac
	return 1
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

bin=$(go env GOBIN)
[ -n "$bin" ] || bin=$(go env GOPATH | cut -d: -f1)/bin
acron=$bin/acron

# The source: the checkout of this script, or the module at the ref.
checkout=
case $0 in
install.sh | */install.sh)
	here=$(cd "$(dirname "$0")" && pwd)
	if [ -z "$ref" ] && [ -f "$here/go.mod" ] && [ "$(sed -n 1p "$here/go.mod")" = "module $module" ]; then
		checkout=$here
	fi
	;;
esac
if [ -n "$checkout" ]; then
	echo "Installing acron from $checkout..."
	(cd "$checkout" && go install ./cmd/acron) </dev/null
else
	# The version of the ref, so that the command and the app are of the same
	# source: latest is the latest release, or the latest commit of main.
	version=$(cd "$tmp" && go list -m -f '{{.Version}}' "$module@${ref:-latest}" </dev/null) || fail "acron has no version ${ref:-latest}"
	echo "Installing acron $version..."
	(cd "$tmp" && go install "$module/cmd/acron@$version") </dev/null
fi
echo "Installed $acron ($("$acron" version </dev/null))"

if [ "$service" = yes ]; then
	# Whether the daemon runs, before it is registered again: acron status
	# exits with 1 when it cannot reach it.
	running=yes
	"$acron" status >/dev/null 2>&1 </dev/null || [ $? -ne 1 ] || running=
	# acron install asks whether to import the extension of Raycast.
	hint="to install the command only (without a systemd of the user, for one), run this again with -no-service"
	if [ -n "$tty" ]; then
		"$acron" install </dev/tty || fail "acron install failed; $hint"
	else
		"$acron" install </dev/null || fail "acron install failed; $hint"
	fi
	if [ -n "$running" ]; then
		"$acron" restart </dev/null
	else
		"$acron" start </dev/null
	fi
fi

if [ "$mcp" = ask ]; then
	mcp=no
	if command -v claude >/dev/null 2>&1; then
		if ask "Register acron with Claude Code as an MCP server (acron mcp -add; an acron registered before is replaced)?"; then
			mcp=yes
		else
			echo "Register acron with Claude Code later with: acron mcp -add"
		fi
	fi
fi
if [ "$mcp" = yes ]; then
	if command -v claude >/dev/null 2>&1; then
		"$acron" mcp -add </dev/null
	else
		echo "claude is not found: register acron with Claude Code later with: acron mcp -add"
	fi
fi

# The app (macOS): updated where it was installed, or asked for.
if [ "$os" = Darwin ] && [ "$app" != no ]; then
	dest=
	for d in /Applications "$HOME/Applications"; do
		if [ -d "$d/acron.app" ]; then
			dest=$d
			break
		fi
	done
	if [ "$app" = ask ]; then
		app=no
		if [ -n "$dest" ]; then
			app=yes
		elif ask "Build and install the app of acron for macOS (the menu bar and the summary in a window)?"; then
			app=yes
		fi
	fi
fi
if [ "$os" = Darwin ] && [ "$app" = yes ]; then
	xcode-select -p >/dev/null 2>&1 || fail "the app needs the Xcode Command Line Tools: run xcode-select --install, then this again with -app"
	if [ -n "$checkout" ]; then
		src=$checkout
	else
		command -v git >/dev/null || fail "the app needs git, to clone acron"
		# The commit of a pseudo-version, or the tag of a release. Not
		# shallow: the build counts the commits for the version of the app.
		rev=$version
		if echo "$version" | grep -Eq '[0-9]{14}-[0-9a-f]{12}$'; then
			rev=${version##*-}
		fi
		echo "Cloning acron at $rev..."
		git clone -q --filter=blob:none "$repo" "$tmp/acron" </dev/null
		git -C "$tmp/acron" -c advice.detachedHead=false checkout -q "$rev" </dev/null
		src=$tmp/acron
	fi
	echo "Building the app..."
	"$src/app/build.sh" >/dev/null </dev/null
	if [ -z "$dest" ]; then
		dest=/Applications
		if [ ! -w "$dest" ]; then
			dest=$HOME/Applications
			mkdir -p "$dest"
		fi
	fi
	[ -w "$dest" ] || fail "$dest is not writable"
	installed=$dest/acron.app
	# The app running is asked to quit, and started again.
	if pgrep -x acron-app >/dev/null; then
		echo "Quitting the app of acron..."
		osascript -e 'ignoring application responses' -e "tell application id \"$id\" to quit" -e 'end ignoring' >/dev/null 2>&1 </dev/null || true
		i=0
		while pgrep -x acron-app >/dev/null; do
			i=$((i + 1))
			if [ "$i" -eq 10 ]; then
				pkill -x acron-app || true
			fi
			[ "$i" -le 20 ] || fail "the app of acron did not quit; quit it from its menu and run this again"
			sleep 1
		done
	fi
	echo "Installing $installed..."
	staged=$dest/.acron.app.new
	rm -rf "$staged"
	ditto "$src/app/build/acron.app" "$staged"
	rm -rf "$installed"
	mv "$staged" "$installed"
	open "$installed"
fi

case ":$PATH:" in
*":$bin:"*) ;;
*) echo "Add $bin to PATH, to run acron." ;;
esac
