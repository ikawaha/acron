//go:build unix

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// lockHome makes sure that no other daemon runs on the data directory,
// before the database is opened. It holds a lock on daemon.lock until the
// returned function is called (or the process ends), and refuses to start
// while a daemon of an older version, which takes no lock, runs on it.
func lockHome(home string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(home, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another acron daemon runs on %s", home)
	}
	if pid := olderDaemon(filepath.Join(home, "daemon.log")); pid != 0 {
		f.Close()
		return nil, fmt.Errorf("an acron daemon of an older version (pid %d) runs on %s; stop it first (acron stop, or acron restart after installing)", pid, home)
	}
	return func() { f.Close() }, nil
}

var startedPID = regexp.MustCompile(`msg="acron started".* pid=(\d+)`)

// olderDaemon is the pid of the daemon that the last lines of the log say
// started and did not stop, when a process of acron still runs with it.
func olderDaemon(logPath string) int {
	f, err := os.Open(logPath)
	if err != nil {
		return 0
	}
	defer f.Close()
	pid := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := startedPID.FindStringSubmatch(line); m != nil {
			pid, _ = strconv.Atoi(m[1])
		} else if strings.Contains(line, `msg="acron stopped"`) {
			pid = 0
		}
	}
	if pid == 0 || pid == os.Getpid() || syscall.Kill(pid, 0) != nil {
		return 0
	}
	// The pid may be another process now, after a crash.
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil || !strings.Contains(filepath.Base(strings.TrimSpace(string(out))), "acron") {
		return 0
	}
	return pid
}
