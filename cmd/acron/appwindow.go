package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// compactSize is the size of the window of the summary page.
const compactSize = "420,900"

// appWindow is the command that opens u in a window of its own, with no
// address bar or tabs (the --app mode of Chrome, Edge and Chromium), to keep
// beside other windows; nil when there is none of them. The browser may go
// on after the window opens: start the command, and do not wait for it.
func appWindow(u string) *exec.Cmd {
	args := []string{"--app=" + u, "--window-size=" + compactSize}
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		for _, name := range []string{"Google Chrome", "Microsoft Edge", "Chromium", "Brave Browser"} {
			for _, dir := range []string{"/Applications", filepath.Join(home, "Applications")} {
				if app := filepath.Join(dir, name+".app"); exists(app) {
					return exec.Command("open", append([]string{"-na", app, "--args"}, args...)...)
				}
			}
		}
	case "windows":
		var dirs []string
		for _, v := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if d := os.Getenv(v); d != "" {
				dirs = append(dirs, d)
			}
		}
		for _, rel := range []string{`Google\Chrome\Application\chrome.exe`, `Microsoft\Edge\Application\msedge.exe`} {
			for _, d := range dirs {
				if exe := filepath.Join(d, rel); exists(exe) {
					return exec.Command(exe, args...)
				}
			}
		}
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if exe, err := exec.LookPath(name); err == nil {
				return exec.Command(exe, args...)
			}
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
