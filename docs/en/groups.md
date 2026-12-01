# Groups and the queue

Put jobs that use the same resource (such as one server) in a group to limit how many run at a time.

```yaml
# ~/.acron/groups/example-api.yaml
description: the API of example.com
max_concurrent: 1         # the number of slots. The jobs of the group run at this number at most, all together
min_gap: 30s              # at least this long from one start to the next (none if omitted)
cooldown: 1m              # at least this long from an end to the next start (none if omitted)
queue: strict             # strict (default, no overtaking) / backfill (a later run may take a free slot first)
starve_after: 30m         # with backfill, a run that waited this long is not overtaken any more (default 30m)
```

- When the slots of a group are too few, a `within` job may not succeed in time. When you see a `within` job with `get_job`, `create_job` or `update_job`, acron estimates the slot time that the jobs of the group use in 1 hour, from their usual run time (the median of the latest successes) and their frequency (a `within` job runs once in its `within`). If that is more than the number of slots of the group x 1 hour, acron shows it in `warnings` (the job is saved all the same; paused jobs and jobs that have not succeeded yet are not counted; `list_jobs` does not show it).

```yaml
# ~/.acron/jobs/sync-example.yaml (excerpt)
groups: [example-api, local]  # a job can be in several groups
weight: 1                     # the number of slots it uses in each group (1 if omitted). Make it larger for a heavy job
max_wait: 20m                 # it waits this long at most. After that it is skipped without starting (no limit if omitted)
```

- A job whose time has come gets a run record as `queued` (waiting), and starts when it can take a slot in all the groups it belongs to. It takes slots only when it can take all of them, so there is no deadlock.
- Waiting runs start in the order of the deadline of `max_wait`, the nearest first (runs without a deadline come last, in the order they came). When a run is waiting in a group with `queue: strict`, the later runs that use that group do not overtake it. Runs of other groups go ahead.
- In a group with `queue: backfill`, a later run starts first if it fits in a free slot. When a waiting run has waited `starve_after` (or half of its own `max_wait`), no more runs overtake it.
- Lookahead: in a group with `queue: backfill`, when a run with a deadline (`max_wait` or the deadline of `within`) is waiting for a slot, acron assumes that the running runs end in their usual run time (p90), and estimates when that run can take a slot. A later run overtakes it only when it is expected to end by then, or when a slot is free at that time too. Otherwise it waits (the `kind` is `lookahead`, `ahead_of` is the job of the run to let go first, and `ahead_deadline` is its deadline), and the run with the deadline takes the slot first. When a job whose run time is only a reference (fewer than 10 successes) is involved, acron makes no estimate and lets the run overtake as before, and when the later run that waits has waited `starve_after`, it does not make it wait any more.
- `min_gap` and `cooldown` count from the time of the last start and the last end in the group. When the daemon restarts, they are found from the history of runs. At the time a gap opens, the scheduler starts the run without waiting for its 30-second check. A `force` run counts as a start too.
- A run that goes past `max_wait` is recorded as skipped without starting ("waited longer than max_wait").
- When the next time comes while a run is waiting, the second one is not piled up and is recorded as skipped ("previous run is still queued").
- The reason a run waits shows in `queue_reason` (a sentence) and `queue_wait` (items such as the kind `kind`, the group and the time the wait ends `until`) of the job, in the dashboard and in `acron show`. You can see the slots in use in a group and the jobs that wait in `list_groups`, the dashboard and `acron groups`.
- You can see the whole queue with `list_queue` (`GET /api/queue`, `acron queue`, "Queue" in the dashboard). It returns the waiting runs in the order the scheduler looks at them (the nearest time of skipping or deadline first, then the order they were queued; the `max_wait` and the deadline of `within`), each with the reason, the time it has waited, the time it is skipped, whether it holds back the runs behind it (`holds_back`), and whether it is skipped or becomes overdue when its deadline passes (`on_deadline`: `skip` / `overdue`). It also returns the runs that use slots (the start, the time of the timeout, the groups and the weight) and the slots of each group. Waits of jobs without a group (blackout, retries) are in it too. With `tag` (jobs that have all of them) and `group`, you can narrow it to the runs of the jobs that match and their groups (`acron queue -tag a,b -group g`). The numbers stay the places in the whole queue, and the slots in use of a group count the runs of other jobs too.
- The pages of the queue and the timeline are in [the dashboard](dashboard.md).
- **Cannot start** (`blocked`): a job in a group that is not defined, and a job whose `weight` is larger than the slots of its group, do not start until the job or the group is fixed (other jobs are not stopped). Without `max_wait`, it waits forever.
  - The state of the job becomes cannot start, and it is listed next to failures. The dashboard shows it as a red square, and the page of the job has a red frame that tells how to fix it. The page of the queue shows it as "Runs that cannot start", apart from ordinary waits, with how to fix it (it has no place in the order).
  - When acron finds that a run cannot start, it tells once for each run as an event (`blocked`) (a notification of the OS, `notify.command`).
  - It also tells in `warnings` (⚠) when you create or change a job. The job is saved (a group file may be put later).
  - `acron status` shows it as a warning, and `acron queue` shows it in the first rows, with how to fix it. `list_queue` puts it in `blocked`, and `/api/status` puts it in `blocked` and the number of waiting runs `queued_runs`.
- A job without a group starts at once, as before.
- A manual run (`run_job`, `acron run`, "Run now" in the dashboard) waits for the slots of the group too. With `force` (`acron run -force`, "Run, ignoring the limits"), it starts at once.
- When you pause a job, its waiting scheduled runs are cancelled (manual runs stay). `cancel_job` cancels the waiting runs too. A waiting run runs with the definition of the job at the time it starts.
- When the daemon stops, the waiting runs stay, and the daemon that starts next goes on with them.
- You create a group with `create_group` / `update_group` / `delete_group` of MCP, or with a file. You cannot delete a group that has jobs in it.
