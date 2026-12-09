# acron documentation

These pages tell the features of acron in detail. For an overview, see the [README](../../README.md).

## Getting started

- [Install and settings](install.md): install, register as a service of the OS, the settings file (`~/.acron/config.yaml`) and the time zone, environment variables

## Jobs

- [Jobs](jobs.md): command jobs and prompt jobs, job files (`~/.acron/jobs/<name>.yaml`), tags, a trial run (dry run), pausing and stopping a running run, retries and reruns, runs when the daemon was down (`catch_up`), environment variables for jobs, run history and estimates of how long runs take
- [Schedules](schedules.md): intervals, daily, weekdays, weekly, monthly, once, cron, run within a time (`within`), spreading (`spread`), hours not to start in (`blackout`)
- [Checks](check.md): run only when there are new items (`check`)
- [Groups and the queue](groups.md): the limit on how many run at a time, the queue, overtaking (`backfill`) and looking ahead, runs that cannot start

## See and know

- [Dashboard](dashboard.md): the pages for the overview, the queue, the timeline and the summary
- [The app (macOS)](app.md): an app that stays in the menu bar and shows the summary page in a narrow window
- [Raycast (macOS)](raycast.md): an extension that shows what the summary page shows in Raycast
- [Notifications of failures](notify.md): notifications of the OS, a notify command (Slack and the like), events
- [Telemetry](telemetry.md): traces, metrics and logs of OpenTelemetry

## Connect

- [MCP tools](mcp.md): tools for Claude Code and other clients
- [CLI](cli.md): the `acron` command
- [Start the scheduled tasks of ECS from acron](ecs.md): `contrib/ecs`
- [On a server](server.md): server mode (logins through the OIDC of an ALB, API keys, roles, a record of operations) and the health check

## Others

- [Security](security.md)
- [Development](development.md): generating code and tests
