# Install and settings

## Install

### In one line (macOS and Linux)

```sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh -s -- -no-app main   # with arguments
```

`install.sh` does these in turn. Run it again to update acron.

1. It installs acron with `go install github.com/ikawaha/acron/cmd/acron@<ref>`. The ref is the latest release by default (the latest commit of main while there is none), or a tag, a branch or a commit you give. It needs Go (a Go older than 1.27 of go.mod, if 1.21 or later, fetches Go 1.27). Run as `./install.sh` in a checkout of the repository, it installs the checkout
2. It registers acron with the OS by `acron install`, and starts it by `acron start`, or by `acron restart` when it runs (the runs going on keep going under their supervisors). On macOS with Raycast, `acron install` asks whether to import the extension ([Raycast](raycast.md))
3. With `claude`, it asks whether to register acron with Claude Code (`acron mcp -add`)
4. On macOS, it asks whether to build the app ([The app](app.md)) and install it in `/Applications` (`~/Applications` when that is not writable). An app installed before is replaced without asking. It needs the Xcode Command Line Tools and git

It asks on the terminal (no by default); without a terminal, it does not ask, and tells the commands to run later.

| Argument | Meaning |
|---|---|
| `-mcp` / `-no-mcp` | Register acron with Claude Code without asking / do not ask |
| `-app` / `-no-app` | Install the app without asking / do not ask (nor replace an app installed before) |
| `-no-service` | Install the command of acron only (do not register it with the OS: a container without a systemd of the user, for one) |
| ref | The version to install (a tag, a branch or a commit) |

On Windows, install it as below.

### By hand

```sh
go install github.com/ikawaha/acron/cmd/acron@latest

acron install   # register it as a service of the OS (macOS: launchd / Linux: systemd --user / Windows: a task at logon)
acron start
acron mcp -add  # register it with Claude Code as an MCP server (user scope, `acron mcp serve` over stdio)
acron ui        # open the dashboard (-compact for the summary in a narrow window)
```

On macOS with Raycast, `acron install` asks whether to import the extension of acron (the summary) into Raycast ([Raycast](raycast.md)).

What `acron mcp -add` registers is a relay (`acron mcp serve`) that Claude Code starts and that talks to the daemon. It does not start the daemon, so run `acron install` and `acron start` first. If the daemon is not running, `/mcp` of Claude Code shows "cannot reach the acron daemon".

`acron install` passes the `PATH` of the shell you ran it in on to the service. If a job cannot find `claude` or `git`, fix your `PATH` and run `acron install && acron restart` (`install` overwrites the earlier registration).

On macOS, acron registers a launchd agent of the user, `~/Library/LaunchAgents/acron.plist`, which starts when you log in. If the daemon stops, it starts again in about 10 seconds. What the daemon writes before it opens its own log (`daemon.log`) stays in `service.log` in the data directory. Where nobody is logged in (only ssh, for example), acron registers it in the domain of the user (`user/<uid>`).

On Linux, acron registers a systemd unit of the user, `~/.config/systemd/user/acron.service`, which starts when you log in (`default.target`). If the daemon stops, it starts again after 10 seconds. A unit of the user stops when you log out, so to keep acron running while you are logged out (on a server), turn on `loginctl enable-linger <user>` (`acron install` tells you this when it is off). A unit registered by an earlier version is tied to `multi-user.target` and does not start when you log in. Register it again with `acron install && acron restart`. The unit says `KillMode=process`: when systemd stops the daemon, it does not stop the supervisors of the runs (so that runs go on across a restart of the daemon; see [The supervisor](jobs.md#the-supervisor-acron-supervise)). With a unit of an earlier version without it, the daemon tells you in the dashboard and in `acron status`: write it again with `acron install && acron restart`. When the daemon starts while runs go on, the journal says "Found left-over process … Ignoring."; it does no harm.

On Windows, acron registers a task in Task Scheduler that runs the daemon as your user at logon (`acron-<user name>`). It needs no administrator rights. The daemon does not run as SYSTEM, and jobs run as your user too. A task cannot hold environment variables, so write the variables to pass on in `service.env` in the data directory, and the daemon reads them from there (`acron daemon -env <file>`). If the daemon stops, it starts again after 1 minute. `acron stop` asks the daemon to stop over the socket, and ends the task if the daemon is still running after 20 seconds. If you registered a Windows service (running as SYSTEM) with an earlier version, run `sc.exe stop acron` and `sc.exe delete acron` in a command prompt of an administrator, and then run `acron install` again.

## The settings file and the time zone

The settings of acron as a whole go in `~/.acron/config.yaml`.

```yaml
name: staging  # the name of this daemon (optional; tells it apart in the dashboard and the telemetry)
timezone: Asia/Tokyo
lang: ja       # the language of the texts the daemon writes (ja / en; if omitted, from the locale)
history: 100   # how many runs each job keeps with their output (100 if omitted)
history_days: 7   # how many days to keep the record of older runs, without output (7 if omitted, 0 to keep none)
notify:        # notifications of failures (notify.md)
  os: true
  repeat: 24h
log:
  max_size: 10MiB   # the limit of the output of one run (0 for no limit)
supervise: true     # run the processes of runs under a supervisor, acron supervise (true if omitted; jobs.md)
```

- `name` is the name of this daemon (up to 64 characters, optional). It tells daemons apart when one machine runs more than one (a daemon for trials, for example): the dashboard shows it after "acron" in the header and in the title of the browser tab (with no name, it shows the address, only when the port is not the default 7319). The page shown before you log in tells the name too, and how to open that daemon (`ACRON_HOME=<data directory> acron ui`). It is also the default instance of the telemetry (`service.instance.id`; see [Telemetry](telemetry.md)). Run `acron restart` after you change it.
- A schedule without `timezone` runs in this time zone. The API, the CLI and the dashboard show times in this time zone too (not in the time zone of the machine of the CLI or the browser).
- `lang` is the language of the texts the daemon writes (the schedule in words, why a run waits, the texts of events and notifications). It is `ja` or `en`, and `ACRON_LANG` wins if it is set. A service of the OS (launchd and the like) often gets no locale, and then the language is English, so write `lang: ja` here to have Japanese. Run `acron restart` after you change it.
- The dashboard shows this `lang` by default too (`lang` of `/api/status`). The button "English / 日本語" in the header switches it, and the browser keeps your choice. The texts the daemon writes (the schedule in words, why a run waits, events) and the descriptions of jobs stay in `lang`, not in the language of the dashboard. The CLI is in English.
- If `timezone` is not there, the daemon looks up the time zone of the OS when it first starts, and writes it. From then on it is fixed, so the times of jobs do not change when the time zone of the OS changes, on a trip for example. If the daemon cannot tell the time zone of the OS, it writes nothing and uses the local time of the OS.
- After you change it, restart the daemon. At start it notices the change, and works out the next times of jobs without `timezone` again in the new time zone. Runs that came due while it was stopped follow `catch_up`.
- You see the time zone in use with `acron status`, at the top of the dashboard, and in `timezone` of `GET /api/status`.

## Environment variables

| Variable | Default | Meaning |
|---|---|---|
| `ACRON_HOME` | `~/.acron` | The data directory (the DB, logs, tokens, `daemon.log`) |
| `ACRON_ADDR` | `127.0.0.1:7319` | The address of the daemon |
| `ACRON_CLAUDE` | `claude` on the `PATH` | The claude CLI that prompt jobs use |
| `ACRON_LANG` | `lang` of `config.yaml`, else from the locale (`LANG` and the like); `en` for anything but Japanese | The language of the schedule in words, why a run waits, and the texts of events (`ja` / `en`) |
| `CLAUDE_CONFIG_DIR` | (the default of claude, `~/.claude`) | The configuration directory of Claude Code that prompt jobs use (the account, settings, MCP servers) |

`ACRON_CLAUDE`, `CLAUDE_CONFIG_DIR` and `ACRON_LANG` (and the locale) are passed to the service from the shell you ran `acron install` in. To change them, set the values and run `acron install && acron restart`. Aliases of your shell (`alias claude=...`) do not work for the daemon.
