package config

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// JobEnv is which variables of the environment of the daemon the processes
// of jobs get: the checks, the commands, and claude of prompt jobs.
type JobEnv struct {
	InheritAll bool     // all of them, as acron did before env.pass
	Pass       []string // names to pass besides BaseEnv; a name may end with * for a prefix
}

// BaseEnv are the variables jobs always get: what commands and claude need
// to run (the path, the home, the user, the shell, the locale, the terminal,
// the proxies, the agent of ssh), the settings of claude and acron, and on
// Windows what the system needs. A name that ends with * is a prefix.
var BaseEnv = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TZ", "TERM",
	"LANG", "LANGUAGE", "LC_*", "XDG_*", "SSH_AUTH_SOCK",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"CLAUDE_CONFIG_DIR", "ACRON_CLAUDE", "ACRON_HOME", "ACRON_ADDR", "ACRON_LANG",
	"__CF_USER_TEXT_ENCODING", // macOS: the text encoding of the user
	// Windows
	"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "TEMP", "TMP",
	"USERPROFILE", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA",
	"ProgramData", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles*",
	"ALLUSERSPROFILE", "PUBLIC", "OS", "NUMBER_OF_PROCESSORS", "PROCESSOR_*",
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_()]*\*?$`)

// JobEnv reads from config.yaml which variables jobs get: BaseEnv and the
// names of env.pass, or all of them with env.inherit_all.
func (c *Config) JobEnv() (JobEnv, error) {
	f, err := c.read()
	if err != nil {
		return JobEnv{}, err
	}
	e := JobEnv{InheritAll: f.Env.InheritAll}
	for _, n := range f.Env.Pass {
		n = strings.TrimSpace(n)
		if !envName.MatchString(n) {
			return JobEnv{}, fmt.Errorf("%s: env.pass %q: give the name of a variable, such as GH_TOKEN, or a prefix such as AWS_*", c.FilePath(), n)
		}
		e.Pass = append(e.Pass, n)
	}
	return e, nil
}

// Filter is the variables of environ (NAME=value) that jobs get, and the
// names of the others.
func (e JobEnv) Filter(environ []string) (pass []string, dropped []string) {
	if e.InheritAll {
		return slices.Clone(environ), nil
	}
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if e.allows(name) {
			pass = append(pass, kv)
		} else {
			dropped = append(dropped, name)
		}
	}
	return pass, dropped
}

func (e JobEnv) allows(name string) bool {
	match := func(p string) bool {
		eq, prefix := strings.EqualFold, strings.HasPrefix
		if runtime.GOOS != "windows" { // the names are case sensitive but on Windows
			eq = func(a, b string) bool { return a == b }
		} else {
			prefix = func(s, p string) bool { return len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) }
		}
		if p, ok := strings.CutSuffix(p, "*"); ok {
			return prefix(name, p)
		}
		return eq(name, p)
	}
	return name != "" && (slices.ContainsFunc(BaseEnv, match) || slices.ContainsFunc(e.Pass, match))
}
