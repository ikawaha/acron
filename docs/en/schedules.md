# Schedules

| type | fields | example | meaning |
|---|---|---|---|
| `every` | `interval` | `{type: every, interval: 30m}` | every 30 minutes. An interval that divides a day runs at multiples from 0:00 (for 30m, at :00 and :30). An interval that does not divide a day runs at that interval from the previous planned time |
| `daily` | `at` | `{type: daily, at: ["09:00", "18:00"]}` | every day at 9:00 and 18:00 |
| `weekdays` | `at` | `{type: weekdays, at: "09:00"}` | weekdays (Mon to Fri) at 9:00 |
| `weekly` | `days`, `at` | `{type: weekly, days: [mon, thu], at: "09:00"}` | every Mon and Thu at 9:00 |
| `monthly` | `day`, `at` | `{type: monthly, day: 1, at: "10:00"}` | on day 1 of every month at 10:00. Months without that day are skipped |
| `once` | `at` | `{type: once, at: 2026-11-27T10:00}` | once, at that time |
| `cron` | `expr` | `{type: cron, expr: "0 9 1-7 * 1"}` | a cron expression (5 fields, or `@every 45m` and the like). For what the other types cannot say |
| `within` | `within`, `min_interval`, `anchor`, `retry_after` | `{type: within, within: 1h}` | runs within 1 hour of the last success, at a time that acron picks ([Run within a deadline](#run-within-a-deadline-within)) |

- Times are read in the time zone of acron ([Config file and time zone](install.md#the-settings-file-and-the-time-zone)). If you give a job an IANA time zone, such as `timezone: America/New_York`, times are read in that one.
- The results of the API and MCP have `schedule_text`, the schedule in words ("weekdays at 9:00"), and `next_runs`, the next 3 planned times. The language of the words is decided by `ACRON_LANG` (`ja` / `en`), `lang` in `config.yaml` and the locale (`LANG` and the like), in this order.
- In a job file, you can also write a string. It can be a cron expression (`"0 9 * * 1-5"`, `@daily` and the like) or a short form (`within 1h`, `every 30m`, `daily 09:00,18:00`, `weekdays 09:00`, `mon,thu 09:00`, `monthly 1 10:00`, `once 2026-11-27 10:00`). A schedule in a string is not rewritten. Even for a cron expression, if a type can say the same thing (`0 9 * * 1-5` is `weekdays`), `schedule_text` puts it in words.
- When you change a schedule with the API or MCP, it is written to the file in the form of type and fields.
- With `spread: 15m`, a job starts later than its planned time by an amount between 0 and 15 minutes, fixed for each job (so even many jobs at minute 0 of every hour do not all start at once). The amount comes from the name of the job (the same idea as `H` of Jenkins) and is the same every time, so you can read the plan. It changes when you rename the job. It is in whole minutes, from 1m to 24h. You cannot give it to a `within` or `once` job. `next_runs`, `next_run_at` and the timeline show the shifted time, and `schedule_text` shows it like "every hour (7m later; spread 15m)".

### Run within a deadline (`within`)

This schedule is for a job where the time need not be exact, but you want it to succeed once an hour. It decides the next run from the previous run, not from a fixed time, so combined with the queue of a group, the starts spread out by themselves.

```yaml
schedule:
  type: within
  within: 1h          # run the next one within this time of the last success (the deadline)
  min_interval: 40m   # never run sooner than this (half of within if omitted)
  anchor: success     # the base: success (when it ended with success, default) or start (when it started, success or failure)
  retry_after: 5m     # after a failure, try again after this time (5m if omitted)
```

```
last success ──[min_interval]──▶ enters the queue ════ interval it may start in ════▶ deadline (within)
   9:00                              9:40                                              10:00
```

- **The first time**: it runs at once. The deadline counts from the time the job was created.
- **Queue**: runs start in the order of the deadline, the nearest first. A run past its deadline starts before other runs without a deadline, and is not overtaken even in a group with `queue: backfill`. Unlike `max_wait`, it is not skipped when its deadline passes (you cannot write `max_wait` for a `within` job).
- **Overdue** (`overdue`): the state of a job that has not succeeded after its deadline. Its run is not dropped. It goes on waiting and starts first. It is overdue while it waits in the queue too. It is listed next to failures and jobs that cannot start, and the dashboard shows it as a red ring. A running job stays running, and a paused job stays paused.
- **After a failure**: it tries again after `retry_after`. If it goes on failing past the deadline, the wait doubles each time (up to `within`). A denial of a tool (`denied`, for a job with `on_denied: fail`) and a permanent failure (`error_kind: permanent` / `config`) do not get better by trying again, so it waits `within`.
- **Runs that do not count**: a stop (`stopped`), an abort (`aborted`) and a skip did no work, so they count neither as the base nor as a failure.
- When the next time comes while a run is running or waiting, no skip is recorded. When the run ends, acron decides the next one again.
- When you cancel a waiting run, the next one comes after `within`.
- It uses no clock times, so `timezone` and `catch_up` are not used.
- In the results of the API and MCP, `next_run_at` is the time it enters the queue next, and `deadline` is the deadline. `next_runs` has one run only.

## Hours not to start in (`blackout`)

You can write hours that you do not want jobs to start in, such as the maintenance of a server or business hours, for jobs and for groups.

```yaml
# a job file: read in the time zone of the schedule of the job (the time zone of acron if none)
blackout: [02:00-04:00, "mon-fri 12:00-13:00", 23:00-01:00]
```

```yaml
# a group file: applies to all the jobs of the group
blackout: [02:00-04:00]
timezone: Asia/Tokyo   # the time zone of acron if omitted
```

- **How to write**: `HH:MM-HH:MM`. You can put days in front (`mon-fri`, `sat,sun`, `fri`).
  - If the end is before the start, it goes on to the next day. `fri 23:00-01:00` is from Friday 23:00 to Saturday 1:00.
  - `24:00` is the end of the day (`sat,sun 00:00-24:00`).
- **A run that comes in the hours**: it waits until they end. The reason it waits shows as "in a blackout window until HH:MM".
  - A scheduled run is not skipped; it waits (it is skipped when it goes past `max_wait`).
  - A waiting run does not stop other runs from overtaking it.
- **Also**
  - A run that was already running when the hours began goes on.
  - A manual run with `force` (`run_job`, `rerun_job`) does not wait for the hours.
  - When the deadline of a `within` job falls in the hours, the start of the hours becomes the deadline (it finishes before the hours).
- **Checks when you register**: taking the hours of the job and of its groups together, the following cannot be used (bad_request in the API, an unusable file in a file). When you change the hours of a group, acron checks the jobs of the group too.
  - The hours go on all the time, so there is no time to start in.
  - For a `within` job, a block of hours without a break lasts `within` or longer.
