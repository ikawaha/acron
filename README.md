<h1 align="center"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/logo/logo-dark.svg"><img src="internal/server/web/logo.svg" height="80" align="bottom" alt="acron: the rabbit running with a bamboo branch on its shoulder, from the Chōjū-jinbutsu-giga scrolls"></picture> acron</h1>

<p align="center">
  <strong>A cron that keeps going, for AI agents (<b>A</b>gent <b>cron</b>).<br>The recurring tasks you ask Claude for keep running after the session is closed.</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/go-%E2%89%A51.27-00ADD8" alt="Go ≥ 1.27">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-AGPL--3.0-blue.svg" alt="License: AGPL-3.0"></a>
  <a href="https://goa.design"><img src="assets/badges/built-with-goa.svg" alt="Built with Goa"></a>
  <a href="https://goa.design/docs/2-goa-ai/"><img src="assets/badges/built-with-goa-ai.svg" alt="Built with Goa-AI"></a>
</p>

<p align="center">
  English | <a href="README.ja.md">日本語</a>
</p>

---

acron is a job scheduler that runs on your machine as a daemon. It runs shell commands and prompts for Claude (`claude -p`) at the times and intervals you set. Claude Code works with the jobs over MCP, and you work with the same jobs in the dashboard, the app and the CLI.

<p align="center">
  <img src="assets/screenshots/overview.png" width="800" alt="The overview of the acron dashboard: the counts by state, the jobs to see to, the running runs, the queue of a group, what comes next and the latest events">
</p>

## Why acron

The cron inside a Claude Code session (`CronCreate`, `/loop`) is gone when the session is closed, and its recurring jobs expire after 7 days. The cron of the OS stays, but you do not hear of its failures, heavy jobs run over each other, and Claude cannot see it.

- **Keeps running** — A daemon runs the jobs, so they go on after the session is closed and after the machine restarts. A run missed while the machine slept runs once when it wakes up.
- **Claude can set it up** — Ask "summarize yesterday's commits every morning at 9", and Claude creates the job over MCP and tells you when it runs next. You can ask Claude for the results, or to stop it, too.
- **You hear of failures** — Failures beginning, going on and over come as notifications of the OS or to Slack (with a command of yours), and so do runs that take far longer than usual.
- **No pile-ups** — Put the jobs that use the same server in a group to limit how many run at a time. The runs that wait line up in a queue, which tells why they wait.

```mermaid
flowchart LR
  C["🤖 Claude Code"] -->|MCP| D
  B["🌐 Dashboard · 🖥️ App"] --> D
  T["⌨️ CLI"] --> D
  subgraph D["acron daemon"]
    S["⏰ Scheduler"]
    Q["🚦 Groups and queue"]
    J[("🗂️ SQLite: state and runs")]
    S --> Q
  end
  F["📄 Job files (YAML)"] <--> D
  Q --> X["⚙️ Commands"]
  Q --> P["💬 claude -p"]
  D --> N["🔔 OS notifications · Slack"]
  D -.-> O["📈 OpenTelemetry"]
```

## Dashboard and app

In the dashboard in your browser (`acron ui`), you see the jobs and their details, the output of the runs, the queue and the timeline, and run, pause or edit jobs.

<p align="center">
  <img src="assets/screenshots/jobs.png" width="800" alt="The list of the jobs and the detail of one: its schedule, the next runs, how long it usually takes and its runs">
</p>

The timeline draws the runs of the jobs over time: where they overlap, which runs took long, and what runs next.

<p align="center">
  <img src="assets/screenshots/timeline.png" width="800" alt="The timeline: a row for each job with bars for the runs that ended, the time they waited in the queue, and the runs to come">
</p>

The app for macOS shows the number of jobs to see to in the menu bar, and a summary in one narrow window to keep beside your other windows.

<p align="center">
  <img src="assets/screenshots/compact.png" width="320" alt="The summary window of the app: the counts by state, the jobs to see to, the running runs, the queue and what comes next">
</p>

## Features

- **Command and prompt jobs** — Run a shell command, or a prompt for Claude (`claude -p`, with the model, the tools it may use and the permission mode).
- **Many kinds of schedules** — Intervals, daily, weekdays, weekly, monthly, once and cron expressions. `within` for jobs that should succeed about once an hour, at times acron picks; `spread` to keep jobs from all starting on the hour; `blackout` for hours not to start in.
- **Checks first** — Run a job only when its check command finds new items. acron remembers the items done, and can run once per item.
- **Groups and a queue** — How many run at a time, gaps between starts, backfilling, and a look ahead with how long runs usually take. You see why and in what order runs wait.
- **Retries and reruns** — Retries after failures and timeouts, `rerun` of a past run with its input, and `catch_up` for runs missed while the machine slept or the daemon was down.
- **Notifications** — Failures beginning, going on and over, runs that cannot start, runs that do not end, and files that cannot be used, as notifications of the OS and to a command of yours (for Slack and the like).
- **Estimates** — From the latest successes, how long a job usually takes and how long 9 runs in 10 take, to show the time left and runs longer than usual.
- **Jobs are files** — One YAML file a job (`~/.acron/jobs/<name>.yaml`). Edit them in your editor or keep them in git, and acron notices. Changes over the API keep your comments and the order of the fields.
- **Dashboard, app, CLI and MCP** — All talk to the same daemon, so a change anywhere shows everywhere at once. The dashboard is in English and Japanese.
- **On a server** — Logins through the OIDC of an AWS load balancer (ALB), roles from e-mail addresses (see only, or operate), API keys with a role, and a record of who did what.
- **OpenTelemetry** — Traces, metrics and logs for each run, with an example dashboard for Grafana.
- **Scheduled tasks of ECS** — A tool for acron to start the tasks of ECS and wait for them, in place of EventBridge (`contrib/ecs`).
- **macOS, Linux and Windows** — Runs as a launchd agent, a systemd user unit, or a Windows task at logon. The daemon runs on these three only (the CLI talks to it over a socket).

## Install

On macOS and Linux, one line installs it: it builds acron with Go, registers it with the OS and starts it, and asks whether to register it with Claude Code (and on macOS, whether to install the app). With Raycast, it asks whether to import the extension too. Run it again to update acron (the runs going on keep going):

```sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh
```

To install it by hand, acron needs Go 1.27 or later:

```sh
go install github.com/ikawaha/acron/cmd/acron@latest
```

Register it with the OS, start it, and register it with Claude Code:

```sh
acron install   # macOS: launchd / Linux: systemd --user / Windows: a task at logon
acron start
acron mcp -add  # register acron with Claude Code as an MCP server
acron ui        # open the dashboard
```

`acron mcp -add` registers a relay that Claude Code starts, which talks to the daemon: start the daemon first, or Claude Code cannot reach acron. Other MCP clients (Codex, Cursor and the like) can use acron too: [MCP tools](docs/en/mcp.md#clients-other-than-claude-code) tells how to register it.

[Install and settings](docs/en/install.md) tells more, [the app](docs/en/app.md) how to build the app for macOS, and [Raycast](docs/en/raycast.md) how to import the extension of Raycast.

## Getting started

Ask Claude Code:

```text
> On weekday mornings at 9, summarize yesterday's commits and add them to docs/daily.md
```

Claude creates a prompt job, and tells you its schedule ("weekdays 9:00") and its next three runs. You can create jobs with the CLI as well:

```sh
acron create backup -schedule "daily 03:00" -command "./scripts/backup.sh" -workdir ~/src/app
acron ls
acron run backup      # run it now
acron logs backup     # see its output
```

## Documentation

[The documentation](docs/en/README.md) tells the features in detail ([in Japanese](docs/ja/README.md)). For example:

- [Jobs](docs/en/jobs.md) (job files, prompt jobs, retries, runs)
- [Schedules](docs/en/schedules.md) and [checks](docs/en/check.md)
- [Groups and the queue](docs/en/groups.md)
- [Notifications](docs/en/notify.md)
- [MCP tools](docs/en/mcp.md) and [the CLI](docs/en/cli.md)
- [On a server](docs/en/server.md) and [security](docs/en/security.md)

## License

[AGPL-3.0-only](LICENSE) (not any later version), except the extension of Raycast in `raycast/`, which is under the [MIT license](raycast/LICENSE)

---

<sub>The icon is the rabbit running with a bamboo branch on its shoulder, from the first scroll of the Chōjū-jinbutsu-giga of Kōzan-ji, traced into vectors from an image of the copy (by Maeda Kan'gyō, 1886) in the Tokyo National Museum. Source: <a href="https://colbase.nich.go.jp/collection_items/tnm/A-12483">ColBase</a>.</sub>
