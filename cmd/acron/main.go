// Command acron is a persistent cron job manager for AI agents.
//
// The daemon runs jobs on schedule and serves the REST API, the MCP endpoint
// (/mcp) and the dashboard; the other subcommands talk to it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"sort"
	"time"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/supervise"
)

type command struct {
	usage string
	run   func(*config.Config, []string) error
}

// noArgs are the commands that take no arguments: they do nothing when
// given some, so that a mistyped "restart -h" does not restart the daemon.
var noArgs = map[string]bool{
	"daemon": true, "install": true, "uninstall": true, "start": true, "restart": true,
	"status": true, "groups": true, "version": true, "raycast": true,
}

// nameFirst are the commands that take a name or a subcommand before their
// flags, if any: their flags do not see a -h first, so they are told here.
var nameFirst = map[string]bool{"show": true, "logs": true, "token": true, "oauth": true}

var commands = map[string]command{
	"daemon":      {"run the daemon in the foreground", cmdDaemon},
	"install":     {"register the daemon with the OS service manager (launchd / systemd --user / Windows)", cmdService("install")},
	"uninstall":   {"unregister the daemon from the OS service manager", cmdService("uninstall")},
	"start":       {"start the registered daemon", cmdService("start")},
	"stop":        {"stop the registered daemon and the runs going on: stop [-keep]; -keep leaves the runs going under their supervisors, for the daemon to take back when it starts (macOS and Linux)", cmdService("stop")},
	"restart":     {"restart the registered daemon; the runs going on keep going under their supervisors, and the daemon takes them back (macOS and Linux)", cmdService("restart")},
	"ls":          {"list jobs: ls [-sort state|name|next_run|last_run] [-r] [-state failing,blocked,overdue,queued,...] [-tag a,b] [-group g] [-by group]", cmdList},
	"status":      {"show the daemon status and list jobs; exits 1 when the daemon cannot be reached, 2 when it does not work (its scheduler is stuck)", cmdStatus},
	"create":      {"create a job: create <name> -schedule \"daily 03:00\" (-command <cmd> | -prompt <text>) [-workdir d] [-tag a,b] [-group g] [-timeout 30m] [-paused] ...; or create -f job.yaml [<name>] with a file in the form of a job file", cmdCreate},
	"fmt":         {"check job and group files, and list those not in the form acron writes them (-w writes them so): fmt [-w] [-no-workdir] [file|dir ...] (default: ~/.acron/jobs and ~/.acron/groups); -no-workdir does not check that the workdirs are on this machine, as in CI", cmdFmt},
	"show":        {"show a job and its latest runs: show <name>", cmdShow},
	"logs":        {"print the output of a run: logs <name> [-run <id>]", cmdLogs},
	"runs":        {"list the runs of a job kept, newest first: runs [-status failed,timeout] [-limit 30] [-before <id>] <name>", cmdRuns},
	"run":         {"run a job now: run [-force] [-dry-run] <name>; -force starts it even if its groups have no free slots; -dry-run tells what a run would do, without running it", cmdAction("run")},
	"tool-errors": {"list the calls of tools that failed in prompt runs, those that failed in the most runs first: tool-errors [-job name] [-tool Bash] [-since 24h]; -l lists each failed call, the latest first [-n 50] [-before <id>]", cmdToolErrors},
	"events":      {"list the latest events (failures beginning, going on, over; files that cannot be used): events [-n 20]", cmdEvents},
	"groups":      {"list the groups of jobs with their slots and the jobs that wait", cmdGroups},
	"queue":       {"list the runs that wait, in their order and why, and the runs that take slots: queue [-tag a,b] [-group g]", cmdQueue},
	"pause":       {"stop running jobs on schedule: pause [-stop] <name>... | -tag a,b | -group g | -state s | -all", cmdPauseResume("pause")},
	"resume":      {"run paused jobs on schedule again: resume <name>... | -tag a,b | -group g | -state s | -all", cmdPauseResume("resume")},
	"items":       {"the items the check of a job took: items [-status done|failed|dead] <name>; -reset [-keys a,b] forgets them", cmdItems},
	"rerun":       {"run a past run of a job again, with its input: rerun [-force] <name> <run-id>", cmdRerun},
	"cancel":      {"stop the running run of a job: cancel <name>", cmdAction("cancel")},
	"ack":         {"acknowledge the failure of a failing job, its latest run, as seen to, without running it again: ack [-m note] <name>; it is then not among the jobs to see to until a run fails again; -undo takes it back", cmdAck},
	"rm":          {"delete a job with its runs and logs: rm <name>", cmdAction("rm")},
	"ui":          {"open the dashboard in the browser; -logout ends its logins in every browser", cmdUI},
	"audit":       {"list the operations that changed or ran something, the newest first: audit [-job name | -group name] [-n 50]", cmdAudit},
	"token":       {"API keys of the clients of a server, with a role: token create [-role read|write] <name> | token ls | token rm <name>", cmdToken},
	"login":       {"log in to the acron of a server in a browser, to work with it from this machine: login [-read] <server URL>; then ACRON_SERVER=<server URL> acron ls", cmdLogin},
	"logout":      {"take back the login to a server: logout [<server URL>]", cmdLogout},
	"oauth":       {"the authorizations of the MCP clients of a server (server.oidc), one per person and client: oauth ls | oauth rm [-email address] [-client id] [family]", cmdOAuth},
	"mcp":         {"print the command that registers acron with Claude Code (-add runs it); mcp serve is the MCP server on stdio it registers", cmdMCP},
	"raycast":     {"import the extension of acron into Raycast (macOS), the summary of the jobs of this data directory, or import it again after an update; it needs Node.js 22 or later", cmdRaycast},
	"version":     {"print the version", func(*config.Config, []string) error { fmt.Fprintln(stdout, version()); return nil }},
}

func main() {
	// The supervisor of a run, which the daemon starts (internal/supervise):
	// not a command for people, so not in the usage, and it reads no config.
	if len(os.Args) >= 2 && os.Args[1] == "supervise" {
		os.Exit(supervise.Main(os.Args[2:]))
	}
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		usage()
		return
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(stderr, "acron: unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	// The task of the daemon on Windows (see task.go) sets no environment:
	// it names the file to read it from.
	if len(os.Args) >= 4 && os.Args[1] == "daemon" && os.Args[2] == "-env" {
		if err := loadServiceEnv(os.Args[3]); err != nil {
			fmt.Fprintln(stderr, "acron:", err)
			os.Exit(1)
		}
		hideConsole()
		os.Args = append(os.Args[:2], os.Args[4:]...)
	}
	if help, err := checkArgs(os.Args[1], os.Args[2:]); help {
		return
	} else if err != nil {
		fmt.Fprintln(stderr, "acron:", err)
		os.Exit(2)
	}
	cfg, err := config.Load()
	if err == nil {
		// The CLI tells times in the time zone of acron, as the daemon does.
		// The daemon reads it again, and writes it when the file has none.
		if _, loc, tzErr := cfg.Timezone(); tzErr != nil {
			fmt.Fprintln(stderr, "acron: warning:", tzErr)
		} else if loc != nil {
			time.Local = loc
		}
		err = cmd.run(cfg, os.Args[2:])
	}
	if errors.Is(err, flag.ErrHelp) {
		// -h of a command with flags: the flags printed its usage.
		return
	}
	if err != nil {
		fmt.Fprintln(stderr, "acron:", err)
		var ee *exitError
		if errors.As(err, &ee) {
			os.Exit(ee.code)
		}
		os.Exit(1)
	}
}

// checkArgs checks the arguments of a command that takes none, and the
// first one of a command that takes a name first. With -h, it prints the
// usage of the command and tells help: the command is not to run. With any
// argument to a command that takes none, it returns an error. The other
// commands check their arguments with their flags.
func checkArgs(name string, args []string) (help bool, err error) {
	if len(args) == 0 || !noArgs[name] && !nameFirst[name] {
		return false, nil
	}
	if args[0] == "-h" {
		fmt.Fprintf(stdout, "usage: acron %s\n\n%s\n", name, commands[name].usage)
		return true, nil
	}
	if noArgs[name] {
		return false, fmt.Errorf("%s takes no arguments: %q (see acron %s -h)", name, args, name)
	}
	return false, nil
}

func usage() {
	fmt.Fprintln(stderr, "usage: acron <command> [arguments]\n\ncommands:")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(stderr, "  %-10s %s\n", n, commands[n].usage)
	}
	fmt.Fprintln(stderr, "\nenvironment:\n  ACRON_HOME    data directory (default ~/.acron)\n  ACRON_ADDR    daemon address (default "+config.DefaultAddr+")\n  ACRON_CLAUDE  claude CLI used by prompt jobs (default: claude on PATH)\n  ACRON_LANG    language of the schedules in words: ja or en (default: from the locale)")
}

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "devel"
}
