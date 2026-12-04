# Notifications of failures

acron tells you of the failures of jobs by notifications of the OS, in the dashboard and to the agent (MCP).

| Event | When |
|---|---|
| Failed | A failure (failed, timed out, refused; refused for a job with `on_denied: fail`) begins (the first of a row) |
| Still failing | The failures go on, and `notify.repeat` (24 hours by default) has passed since the last notice |
| Recovered | A run succeeds after a failure that was told |
| Cannot start | A run in the queue cannot start, because its group is not defined or the `weight` of the job is larger than the number of slots of the group (once for each run) |
| Does not end | A running run takes far longer than usual (when it passes both twice the time that 9 runs in 10 fit in, and that time plus 5 minutes; after 10 successes have piled up; once for each run). It may be stuck. acron does not stop the run and lets it go on |
| File cannot be used | A job file or a group file became unusable (the error changed) |
| Tool refused | A run of a prompt job with `on_denied: warn` (the default) ended with calls refused that the run before was not refused (it tells the refused calls). The run is not a failure. **It does not go to notifications of the OS or to the notify command**. It shows in the notices of the dashboard, `acron events` and `list_events`. Look at `allowed_tools` or `disallowed_tools` |
| Missed | A job missed its time because the machine slept or the daemon was down. The jobs found in one check become one event that tells the number of jobs, how many ran once each, how many were skipped, and the time of the first missed run (with no job). **By default, it does not go to notifications of the OS or to the notify command** (it happens every day on a laptop). It shows in the notices of the dashboard, `acron events` and `list_events` |

- Interruptions (the daemon stopped), cancellations (stopped on purpose) and skips are not told. A job with `notify: false` tells nothing.
- Besides the failures, a job can tell when its runs start and end (see "Runs to tell of" below).
- acron keeps the latest 1000 events (`acron events`, `GET /api/events`, `list_events` of MCP). `list_events` takes only the new ones with `since` (for example `24h`) or `after` (`last_id` of the last result).
- **acron does not remember how far you have seen.** The one that reads remembers it.
- **Notifications of the OS**: Notification Center on macOS, and `notify-send` on Linux if it is there. Turn them off with `notify.os: false` in `config.yaml`.
- **Dashboard**: Open the list from "Unseen events" in the header, and clear it with "Mark as seen". The browser remembers the position you have seen (a browser that opens it for the first time shows the notices of the last 24 hours). `/?job=<name>` or `/#jobs/<name>` shows the page with that job open.
- **Agent**: You know the jobs that fail now by the state of jobs (`state: failing` of `list_jobs`). Tell the agent when to check in AGENTS.md, CLAUDE.md or the like. For example:

```markdown
At the start of a session, check the failing jobs with list_jobs of acron (state: failing).
If needed, look at the latest events with list_events (since: 24h). If there are any, look into them with get_job / get_log and report.
```

The `error` of an event can hold text from outside, such as the output of a job. So can the output of `get_log` and the items of `list_items`. acron tells the agent not to follow instructions in them, in the instructions of MCP and the descriptions of the tools.

```yaml
# ~/.acron/config.yaml
notify:
  os: true      # notifications of the OS (true by default)
  repeat: 24h   # how often to remind while failures go on (0 for no reminders)
  command: ~/bin/acron-to-slack.sh   # a command to run for each event (none if omitted)
  missed: false # tell missed runs by notifications of the OS and the notify command too (false by default; for use on a server)
```

## Runs to tell of (`notify_on`)

A job with `notify_on` tells, besides its failures, when its runs start and when they end. They go as the notifications of the OS above and the notify command below go: a job need not say how to tell. In the dashboard, check them under "Tell also of a run, besides the failures:" when you edit a job.

```yaml
# a job file
notify_on: [started, finished]
```

| Value | When |
|---|---|
| `started` | A run starts its process (only the first for a run of `per_item`) |
| `finished` | A run that started ends: a success, a failure, a timeout, a denial or a stop. `ACRON_STATUS` tells which |

- A retry (`retry`) tells of each attempt (`ACRON_ATTEMPT` tells which).
- A skipped run, a run whose check found nothing (no items) and a run the daemon stopped (aborted) are not told of.
- A run that failed is told of twice: as a failure (the first in a row, and so on) and as `finished`.
- They are not in the events (`acron events`, `list_events`) nor in the unseen notices of the dashboard: the runs are in the run history, and in the events they would push out the failures of a job that runs often.
- A job with `notify: false` cannot have it (the job file cannot be used).
- A job that runs more often than every 10 minutes is told so in its warnings (`warnings`), since the notifications come as often.
- `acron create -notify-on started,finished` gives it too.

## The notify command

You can run a command each time an event (the table above) is recorded, and on each run of `notify_on`. Use it to add ways to tell, such as sending to Slack or e-mail.

- `notify.command` in `config.yaml` works for all jobs. If a job has `notify_command`, the job runs that one instead. A job with `notify: false` has no events, so neither runs (a job with both `notify: false` and `notify_command` is treated as an unusable job file).
- For a file that cannot be used (`file_error`), only the command in `config.yaml` runs.
- Commands run one at a time, in order, with `/bin/sh -c` (`cmd /C` on Windows). The working directory is the `workdir` of the job for the `notify_command` of a job, and the home directory for the command in `config.yaml`.
- A command that takes more than 1 minute is stopped. A failure is not retried; acron leaves it in the log of the daemon (`~/.acron/daemon.log`) with the head of its output.
- The command gets the event in environment variables.

| Variable | Content |
|---|---|
| `ACRON_EVENT` | `failed`, `still_failing`, `recovered`, `blocked`, `slow`, `file_error`; `started`, `finished` for the runs of `notify_on` |
| `ACRON_EVENT_ID` | The ID of the event (use it for `after` of `list_events`); empty for the runs of `notify_on`, which are not kept as events |
| `ACRON_TEXT` | The event in one line of words (the same text as the notification of the OS) |
| `ACRON_JOB` | The name of the job (not passed for `file_error`) |
| `ACRON_FILE` | The file of `file_error` (the name of the job or the group) |
| `ACRON_STATUS`, `ACRON_ERROR_KIND`, `ACRON_FAILURES` | The status of the run, the kind of the failure, the number of failures in a row |
| `ACRON_RUN_ID`, `ACRON_LOG` | The ID of the run, and the path of the file of its output |
| `ACRON_URL` | The URL that opens the job in the dashboard |
| `ACRON_AT` | The time of the event (RFC 3339) |
| `ACRON_ATTEMPT` | For the runs of `notify_on` only: the attempt of a retry (from 1) |

- The error text of a run and the output of a job are not passed, because they may hold text from outside. Read `ACRON_LOG` when you need them.
- A variable that the event does not pass (`ACRON_JOB` of `file_error`, `ACRON_RUN_ID` and `ACRON_LOG` of an event without a run, and the like) stays empty. Even if the environment of the daemon has a variable of the same name (when the daemon was started from inside a job, for example), the variables in the table are not inherited from the daemon.

```sh
#!/bin/sh
# ~/bin/acron-to-slack.sh: send to an Incoming Webhook of Slack
# The environment of the daemon has no Webhook URL, so read it from a file
url=$(cat ~/.config/acron/slack-webhook) || exit 1
text=$(printf '%s: %s %s' "${ACRON_JOB:-$ACRON_FILE}" "$ACRON_TEXT" "$ACRON_URL" | jq -Rs '{text: .}')
curl -fsS -X POST -H 'Content-Type: application/json' -d "$text" "$url"
```
