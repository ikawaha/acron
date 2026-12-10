# Jobs

| kind | What it runs |
|---|---|
| `prompt` | Runs `claude -p --output-format stream-json --verbose` and gives it the prompt on standard input ([prompt jobs](#prompt-jobs)) |
| `command` | Runs the command with `/bin/sh -c` (`cmd /C` on Windows) |

- `schedule`: when to run. You write it with a type (`type`) and the fields of that type ([Schedules](schedules.md)).
- A `once` job pauses itself after it runs, and stays with its run history. Its state is `done` if it succeeded and `failing` if it failed. You can run it again as often as you like with `acron run` ("Run now" in the dashboard). To plan it again, change the time with `update_job`, then `resume_job`. You cannot register a `once` job with a time that has passed.
- `catch_up`: whether to run the times that passed while the machine slept or the daemon was stopped, once when it is back (`once`, the default), or to skip them (`skip`). A run is missed when it is 2 minutes or more late. However many times were missed, it runs once. That run has the trigger `catch_up`, and keeps the number of missed times and the first of them (`missed`, `missed_since`). The dashboard shows it in the history as "stands for 8 missed times (since 06:00)". The missed times of one check are also gathered into one event ([Notifications of failures](notify.md)).
- When the last run has not ended, acron skips the next time and records it.
- A run that passes `timeout_minutes` (30 minutes by default) is stopped, with its child processes.
- acron keeps the run history and the logs for each job ([Run history](#run-history)).

## prompt jobs

- There are 3 fields for tools. A prompt job runs unattended, so nobody answers a question about permission.

| Field | Flag | Meaning |
|---|---|---|
| `allowed_tools` | `--allowedTools` | **Adds** tools that may be used without asking (for example `Read`, `Bash(git log:*)`). It is **not a limit**. What Claude Code runs without asking (such as commands that only read), and the tools you allow in the settings of Claude Code, are used even if they are not here. |
| `disallowed_tools` | `--disallowedTools` | Makes tools unavailable (for example `Bash`, `Edit`, `Bash(git push:*)`). |
| `tools` | `--tools` | Limits the built-in tools to these (for example `[Read, Grep]`). `[]` means no built-in tools (only the tools of MCP). Without it, the default built-in tools. |

- These, and `model`, `permission_mode`, `prompt`, `sandbox` and `on_denied`, are fields of prompt jobs only. If you write them in a command job, acron does not ignore them silently. It treats the file as a job file that cannot be used (bad_request in the API).
- acron receives the stream of the messages of the session (a JSON object a line, the result last) and keeps it in `~/.acron/logs/<job ID>/<run ID>.jsonl`. The log holds the answer (`result`) and the standard error.
- The state of a run comes from the result, not from the exit code.
  - When a tool that asked for confirmation was refused, acron records the refused tools in `denied_tools`, and what they were called for in `denied_calls`, as `Bash(git fetch origin)` (the form of `allowed_tools`; each call once, up to 20, the argument cut to 200 characters). The run history of the dashboard shows them too. `on_denied` decides the state of the run:
    - `on_denied: warn` (the default, when it is left out): the run ends as claude says. If claude did the work another way, or told that it could not, and ended normally, the run is `success`. Only when calls are refused that the run before was not refused, acron records one `denied` event ([Notifications of failures](notify.md)).
    - `on_denied: fail`: the run is `denied`. It counts as a failure and is not run again. For jobs whose work is not done when any tool is refused (such as a deploy or a push).
    - To let the run use a tool, add it to `allowed_tools` (such as `Bash(git fetch:*)`); to keep it from the run, write it in `disallowed_tools`. Claude does not get the tools of `disallowed_tools`, so they are not refused either.
  - An error of the API, or the limit of turns or budget: `failed`. acron records the kind of failure in `error_kind` (`transient`: temporary, such as congestion or the network; `permanent`: a mistake of the model, or not logged in; `config`: a problem in the settings of the job).
- The record of a run also keeps the cost (`cost_usd`) and the number of turns (`num_turns`).
- It also keeps how many times the run called tools (`tool_calls`), and how many of the calls failed (`failed_tool_calls`). A call failed when the tool ran and told an error (a command that exited non-zero, a file not found, an Edit whose string to replace was not found, and so on), even if claude got past it afterwards. Calls that were refused are not counted (see `denied_calls`). acron keeps the first 50 calls that failed of each run in its database, as long as the record of the run: the call as `Bash(ls /x)` (as in `denied_calls`), the error the tool told (on one line, up to 300 characters), and the key of the item for a job that runs a process for each item. `list_tool_errors` (`GET /api/tool-errors`, `acron tool-errors`) lists them by job, tool and while (`since`): the calls that failed in the most runs come first (those that fail run after run, which tell what to fix in the prompt, `allowed_tools` or the workdir), with how many calls the runs of the while made and how many failed.

### Sandbox (`sandbox`)

The inside of a command you allow with `allowed_tools` (`Bash(python3:*)`, `Bash(npm test:*)` and so on) does not go through the permission checks of Claude Code. Without a sandbox, that command runs with the permissions of acron: it can read and write anywhere, and connect anywhere. With `sandbox`, the commands that run in Bash run inside the sandbox of Claude Code (Seatbelt on macOS, bubblewrap on Linux), and their reach is limited.

```yaml
sandbox:
  read: [~/.gitconfig]        # places under the home directory that may be read (the working directory can always be read)
  write: [out]                # places that may be written (the working directory can always be written)
  network: [api.github.com]   # hosts that may be connected to (without it, nowhere)
  allow_bash: false           # true runs every command without asking (inside the sandbox)
```

- `sandbox: {}` runs with the defaults. Without `sandbox`, there is no sandbox.
- **Reading**: under the home directory, only the working directory and the places in `read` and `write` can be read (not `~/.ssh`, `~/.aws` and the like). Outside the home directory (the OS, Homebrew and so on) can be read. But the data directory of acron (`ACRON_HOME`) and the settings of Claude Code (`~/.claude`, `~/.claude.json`, `CLAUDE_CONFIG_DIR`) cannot be read, even outside the home directory.
- **Places in common use**: for git, add `~/.gitconfig` to `read`. For gh, add `~/.config/gh` to `read` (and `api.github.com` to `network`). For Go tests, add the toolchain (if `go env GOROOT` is under the home directory) and the module cache to `read`, and the build cache to `write`.

```yaml
sandbox:
  read: [~/.gitconfig, ~/sdk, ~/go/pkg/mod]
  write: [~/Library/Caches/go-build]   # macOS. On Linux, ~/.cache/go-build
  network: [proxy.golang.org, sum.golang.org]
  allow_bash: true
```
- **Writing**: only the working directory and the places in `write` (and the temporary directory that Claude Code adds). The data directory of acron and the settings of Claude Code cannot be written, even inside a temporary directory (such as under `/tmp`).
- **Network**: only the hosts in `network` can be connected to (`*.example.com` works too). Without it, nowhere. The traffic of the Claude API belongs to claude itself, so it is not affected.
- Write places as an absolute path, `~/...` (the home of the daemon), or a path relative to the working directory.
- **Places that cannot be opened**: the working directory, `read` and `write` cannot hold the whole home directory (the home directory or above), the data directory of acron, or the settings of Claude Code. That includes places that contain them, and places inside them. Saving gives an error, and a rerun of an input saved before also fails. This is so that a job file cannot add a job without a sandbox, and the settings of Claude Code cannot be changed to widen the sandbox of the next run. acron follows symbolic links when it checks. `ACRON_STATE_DIR` is also inside the data directory, so commands in the sandbox cannot use it.
- **Sockets**: the sandbox stops connections to Unix sockets. The socket of acron (`acron.sock`) cannot be reached either.
- **`allow_bash`**: if true, every command of Bash runs without asking, even if it is not in `allowed_tools` (inside the sandbox). It is for jobs where you cannot list the commands beforehand, such as a code review that runs tests.
- acron does not allow a rerun outside the sandbox (`allowUnsandboxedCommands: false`), and fails when the sandbox is not available instead of passing through (`failIfUnavailable: true`). Claude cannot run a command outside that the sandbox stopped.
- A job with a sandbox does not read the project settings of the working directory (`.claude/settings.json`, `.claude/settings.local.json`) (`--setting-sources user`). This is so that a PR checked out in the working directory cannot change the settings and widen the sandbox. The user settings (`~/.claude/settings.json` and so on) are read. The settings of MCP servers (`~/.claude.json`) are read as user settings too, so you cannot leave them out. `permissions` and `sandbox` (such as `excludedCommands`) in the user settings also work for the job, and may widen its reach. Write the tools that the project settings allowed in `allowed_tools`.
- It only encloses the commands that run in Bash. It does not enclose claude itself, the tools such as Read and Edit (Claude Code limits them to the working directory with its permission checks), or MCP servers. With `permission_mode: bypassPermissions`, Write and Edit can write anywhere without asking, so acron warns.
- On Linux, bubblewrap and socat are needed. It does not work on Windows (the run fails).
- The settings of the sandbox stay in the input of the run. A rerun or a retry runs with the same reach. The arguments of claude in a dry run show the settings it passes (`--settings`).
- The job can write to the working directory, so for a job that runs code from outside (such as the tests of a PR from a stranger), something placed in `.git/hooks` and the like may run later on your machine. Make a throwaway worktree or clone the working directory for such a job.

## Job files

A job is defined in a YAML file for each job (`~/.acron/jobs/<name>.yaml`). The file name is the job name. Jobs made over MCP, the API or the CLI are written to files too, and you can edit them in an editor or keep them in git.

```yaml
# ~/.acron/jobs/weekday-report.yaml
id: 12                    # acron gives it. Do not change it (so that a job keeps its run history when renamed)
description: Write the report on weekday mornings
kind: prompt              # prompt / command
schedule:
  type: weekdays
  at: "09:00"
catch_up: once            # once if omitted
timeout: 30m              # 30m if omitted. 1m to 24h, in minutes
workdir: /Users/me/src/project
model: sonnet
allowed_tools:
  - Read
  - Bash(git log:*)
prompt: |
  Summarize yesterday's commits and append them to docs/daily.md.
```

- The daemon watches the files and reads them again at once when they change (it also reads them every minute, in case it misses one).
- If you put a file without an `id`, acron registers it as a new job and adds an `id`. If an `id` is the same as in another file (when you copied a file), acron gives it a new `id`.
- If you change the file name, it is the same job (the same `id`) with a new name.
- A file that cannot be read (a YAML error, an invalid schedule, a `workdir` that does not exist and so on) is not used. A job read before keeps running with the last definition that could be read. The error shows in the dashboard, `acron ls` and `acron show`.
- If you delete the file, the job stops running. The run history stays, and a file with the same `id` takes it over when you put it back. `acron rm` (`delete_job`) deletes the file and the run history together.
- Pause (`pause` / `resume`), the next time, and the run history are kept in SQLite, not in the file.
- When you update over the API, the comments and the order of fields in the file stay. acron does not add the default values that the file leaves out (`timeout: 30m`, `catch_up: once`). If the file was changed from outside and has not been read yet, an update returns a conflict and does not overwrite it.
- `acron create -f job.yaml` creates a job from a file of the same form as a job file (the name comes from the file name; `-f -` reads standard input, and then you give the name as an argument). As with `create_job`, the daemon checks it before registering, and shows a sentence that tells the schedule in words, the next times and `warnings`. Without `workdir`, it is the current directory, and a relative path is relative to the current directory. The registered file is written in the form of the daemon (comments and the form of a schedule written as a string do not stay. To keep them as they are, put the file in `~/.acron/jobs`).
- `acron fmt` checks the files of jobs and groups (by default `~/.acron/jobs` and `~/.acron/groups`; you can pass files or directories too, and files in a directory named `groups` are read as groups) and lists the files that are not in the form that an update over the API gives. If there are any, it ends with exit code 1 and rewrites nothing (use it in CI when you keep jobs in git). With `-w`, it rewrites them to that form. It keeps the comments and the order of fields, and makes the way values are written the same, such as `90m` to `1h30m` and `command: true` to `command: "true"`. For a file that cannot be used, it gives the reason and does not rewrite it, even with `-w`. With `-no-workdir`, it does not check that `workdir` is a directory on this machine (for checking in CI on another machine; it still checks that it is an absolute path). It works when the daemon is stopped. It makes the same checks as the daemon does when it reads files: that `blackout` does not cover all the time (with the times of groups together, if the group directory is also checked), and that the time of a `once` in a new file without `id` has not passed. It treats both as files that cannot be used. As notes (`warning:`), it also gives the same `warnings` as `create_job`, groups that are not defined or have too few slots (when the group directory is also checked), and an `id` that is the same as in another file. Notes do not change the exit code.
- `version` in the result of a job is the version of the definition. It changes every time the file changes. If you pass `version` to `update_job` (`PATCH`) and the job changed after you read it, you get a conflict.
- In "Edit" in the dashboard, you can change the schedule, description, prompt or command, working directory, allowedTools, model, timeout and so on. Before you save the schedule, you can check it with the words and the next 3 times (`POST /api/schedule/preview`). If the job changes elsewhere while you edit, the dashboard tells you and does not overwrite it.
- A secret (such as a token) written in `command` goes into git with the file. Pass secrets in environment variables (with `env.pass` in `config.yaml`) or read them from a file that is not in git.
- The data of the earlier version (which kept definitions in SQLite) is written out to files at the first start.

The scheduler does not rely on timers. Every 30 seconds it compares the real time with the next time. It does not miss a time even on an OS where the timers of Go do not advance during sleep.

The list (`GET /api/jobs`, `list_jobs` of MCP) is sorted on the server and returned in pages. The parameters are `sort` (`state` by default; the order is failing, blocked, overdue, stopped, running, queued, OK, idle, paused, done), `order`, `state` (to filter), `limit` (100 by default, 20 for MCP clients) and `offset`. `total` in the result is the number of all jobs, and `counts` is the number for each state. In the dashboard, a click on a column heading sorts, and the list is in pages of 50.

## Tags

You can give tags to jobs and filter by them. A tag is a label for sorting jobs into kinds. It does not change how a job runs (groups limit how many run at a time).

```yaml
# ~/.acron/jobs/sync-orders.yaml (excerpt)
tags: [example, import]
```

- A tag is 1 to 64 characters. Japanese works too. Spaces and commas (used to separate tags in the input field) are not allowed.
- The list (`list_jobs`, `GET /api/jobs?tag=...`, `acron ls -tag a,b`) keeps the jobs that have **all** the tags you give. You can also filter by group (`group`, `acron ls -group example-api`).
- `tags` in the result of the list is the tags of all jobs, each with its count.
- In the dashboard, a click on a tag above the list filters (if you pick several, the jobs that have all of them). A click on the name of a group on the "Queue" page goes to the list filtered to the jobs of that group. The filters by tag and group work on the "Queue" page too (the slots taken by runs of jobs that the filter leaves out show as a box of "other jobs", without names). Above the list on the Jobs page, the number of jobs in each state is shown. A click filters to the jobs in that state (click again, or "All", to remove it. You can filter the done jobs with "Done". With "Show the done too" on, "All" includes the done jobs). Point at a state to see what it means. When no job matches the filter, a button to remove the filter shows. On the "Jobs" tab in the header, a red dot shows the number of failing and blocked jobs.
- With "By group" on, jobs show together under the heading of their group (a job in several groups shows under each of them; jobs without a group are last). A click on a heading folds that group, and the heading shows only the number of jobs and the number of failing or blocked jobs (to see to). The browser remembers the folded groups. Then there are no pages, and up to 500 jobs show. `acron ls -by group` is the same (without folding).

## Dry run

`dry_run_job` (`acron run -dry-run <name>`, "Dry run" in the dashboard) tells what a job would do if it started now, without running its main process. Use it when you build a check, and to see what a prompt job is given.

- **What you learn**
  - Whether it would wait if it started now, and why (it is running, a blackout, the slots or the interval of a group). Runs that wait before it in the queue are not counted.
  - The items the check found, and what happens to each: to do (`new`), after `max_items`, for the next time (`later`), done (`done`), left out (`dead`). Also the standard error of the check and the reason it failed.
  - Whether the main process would run, and what it is given: the command line (such as the arguments of `claude -p`), standard input (the prompt with the items, or the items), the environment variables acron adds, the working directory and the timeout.
- **What it does not do**: it does not run the main process. It does not record a run, take a slot, or mark an item as done.
- **The command of the check really runs once.** acron gives it `ACRON_DRY_RUN=1`, so the script of the check can tell. Make the check free of side effects.

## Pause and stopping a running run

- A pause (`pause_job`, `acron pause`, "Pause" in the dashboard) only stops new starts. A running run goes on to its end.
- If you write `interruptible: true` in a job, then when you ask a pause to "Stop the running runs too" (`stop_running`, `acron pause -stop`), the run is stopped. A job without it is not stopped, even if you ask.
- To stop, acron sends SIGTERM to the process group, and if it does not end after `stop_grace` (10s by default, 1s to 1m), sends SIGKILL. A job can clean up on SIGTERM. `cancel_job`, a timeout and the stop of the daemon stop it in the same way (`cancel_job` stops it whether or not it is `interruptible`).
- A run stopped on purpose (`cancel_job`, a run stopped by a pause, the cancel of a waiting run) gets the state `stopped` ("Stopped" in the dashboard) and a reason (`canceled`, `stopped by a pause of the job`). The state of the job is "Stopped" too. You can see the results before it in the latest runs and the last success ([Run history](#run-history)). A run stopped by the stop of the daemon is `aborted` as before.

```yaml
# ~/.acron/jobs/crawl.yaml (excerpt)
interruptible: true
stop_grace: 30s
```

### Pause and resume many jobs

- `pause_jobs` / `resume_jobs` (`POST /api/jobs/pause`, `POST /api/jobs/resume`) pause or resume the jobs that match the conditions, all at once. The conditions are `names`, `tag` (has all of them), `group` and `state`. If you combine them, a job must match all of them. For all jobs, write `all: true` explicitly (without conditions, bad_request).
- The result has a `result` for each job (`paused` / `resumed` / `unchanged` / `failed`). For a pause, it also says whether the running run was stopped (`run: stopped`) or goes on (`run: running`). A job that runs once and whose time has passed cannot be resumed and is `failed`; the other jobs go on.
- In the dashboard, filter, pick rows with their checkboxes, and use "Pause" and "Resume" in the bar above. The checkbox in the heading picks all the jobs shown, and when there are several pages, "Pick all n that match" picks from all pages.
- In the CLI, give the same filters as `ls`, such as `acron pause -tag a,b` and `acron resume -group example-api`. It shows the targets and asks you to confirm before it runs.

## Retry (`retry`)

A failed run can be run again after some time. Without `retry`, acron does not run it again. The work of a prompt job (writing a note, commenting on a PR and so on) may pile up when it is done again.

```yaml
retry:
  max_attempts: 3          # how many runs in all, with the first (2 to 10, 3 if omitted)
  backoff: 1m              # the first wait (10s to 30m, 1m if omitted). It doubles each time, up to 30m
  on: [failed]             # which runs to repeat: failed (if omitted), timeout, aborted
```

- `retry: {}` means all defaults.
- A retry enters the queue as a new run with `trigger: retry`, and waits until the time in `not_before`. After that it follows the slots of the groups. It does not disappear when you restart the daemon.
- acron adds up to 10% to the wait, so that many jobs do not retry at the same time.
- **What it does not retry**: permanent failures of a prompt job (`error_kind: permanent` / `config`), and refused tools (`denied`, for a job with `on_denied: fail`). Trying again does not fix them. For `denied`, look at `allowed_tools` again.
- **`timeout` and `aborted`**: acron retries them only when you write them. `aborted` is a run that was partly done when the daemon stopped. Part of the work may be done.
- **When the next scheduled run comes first**: it does not retry, and leaves it to the scheduled run.
- **Notifications**: acron tells only of the last attempt (an event, an OS notification, the notify command). If a retry succeeds, it tells nothing. The count of failures in a row includes the attempts in between.
- **Environment variables for the run**: `ACRON_ATTEMPT` (which attempt it is), and from the 2nd one, `ACRON_RETRY_OF` (the ID of the first run). You can use them to check whether some work was already done.
- When you pause, the waiting retries are canceled.
- You cannot write it in a `within` job. Use `retry_after` of the schedule to run it again.

### Run a past run again (`rerun`)

A run keeps what it gave to the process when it started (the input): the prompt or the command, the working directory, the settings of tools (`allowed_tools`, `disallowed_tools`, `tools`), the sandbox, the model, the permission mode and the timeout. `rerun_job` (`acron rerun <name> <run-id>`, "Rerun with this input" in the output in the dashboard) runs again with that input.

- **The difference from run now**: `run_job` runs with the current definition, and `rerun_job` runs with the input of a past run. Use it, for example, when you fixed the definition and want to try again with the input of the earlier run.
- **What uses the current definition**: groups, slots, retries and notifications are not part of the input.
- **How it starts**: as with `run_job`, it waits for the slots of the group (`force` does not wait). The new run has `trigger: rerun` and keeps the original run in `rerun_of`. acron gives the process `ACRON_RERUN_OF`.
- **When it fails**: if the job has `retry`, the rerun counts as the first attempt and is retried.
- **The input of a retry**: a retry also runs with the same input as the failed run. If you fixed the definition after the failure, the fix runs with "Run now" or the next scheduled run.
- `input` in the result of `get_log` shows the input of the run. A run from before acron kept inputs cannot be rerun (`input_saved: false`).

### The supervisor (`acron supervise`)

On macOS and Linux, the process of a run runs under a supervisor, `acron supervise`, not from the daemon itself (`ps` shows `acron supervise …/<run id>.spec.json`).

- The supervisor runs in a session apart from the daemon. It writes the output of the process to the log (up to `log.max_size`), and at the timeout, or when the run is stopped (a cancel, a pause that stops it, the stop of the daemon), sends SIGTERM to the process group, and SIGKILL after `stop_grace`. It writes how the process ended (its exit code, a timeout, a stop) to a file, and ends; the daemon reads the file and records the run
- Next to the log of the run, while it runs, are `<run id>.spec.json` (what to run), `.stdin` (the standard input, removed once the supervisor opened it), `.lock` (held by the supervisor), `.lock.json` (the numbers of the supervisor and of the process group) and `.exit.json` (how it ended); they are removed once the run is recorded. A run that starts a process for each item (`mode: per_item`) keeps how far it went, and what its items did so far, in `<run id>.items.json`
- **Runs go on across a restart of the daemon**: with `acron restart`, the daemon stops leaving the supervisors and their runs going, and the daemon started again takes them back. A stop that does not say why (a `launchctl bootout` or `systemctl --user restart` by hand, a logout, a shutdown) leaves them too (at a logout or a shutdown, the processes stop anyway). When you install a new version, the new daemon takes back the supervisors of the old one
- **The daemon that takes them back** watches the runs going on, holding their slots of their groups, and records them as usual when they end (notifications, retries, items, usage). You can cancel or pause them too. A run that ended while the daemon was stopped is recorded when the daemon starts, at the time it ended (its notification comes then). While the daemon is stopped, the supervisor still keeps the timeout
- **`acron stop`** stops the runs too, as before (aborted). `acron stop -keep` leaves them, for the daemon of the next `acron start` to take back. `acron uninstall` stops them
- **A run that starts a process for each item** (`mode: per_item`) is taken back too: the daemon watches the process of the item that ran, and when it ends, runs the items left. Left between two items, it goes on with the next. A daemon that stops starts no other item
- **What cannot be taken back**: a run whose supervisor is gone too (a reboot, a supervisor killed) is aborted. On Windows and with `supervise: false`, the runs stop with the daemon, as before
- **Going back to an older version**: stop with `acron stop` (which stops the runs) first. An older version knows nothing of supervisors: it records the runs left as aborted, while their supervisors go on
- A supervisor that ends without telling how the run ended (killed, say) leaves the run aborted (`aborted`), with the error "the supervisor of the run ended without telling how the run ended". The processes left in its process group are stopped too. On Linux, the process ends with its supervisor. The daemon stops the group once it checked that what is left is the supervisor's (the process started when the supervisor said, or, when it ended, the group still has members of it); another process of the same number is left alone
- `supervise: false` in `config.yaml` has the daemon run the processes itself, as before. On Windows, the daemon always does
- The check before the main process ([Checks](check.md)) runs from the daemon

### Runs when the daemon stops

- **A run before it started** (`pending`): nothing was done yet, so the next time the daemon starts, it puts it back in the queue and runs it.
- **A run under a supervisor**: taken back as "The supervisor" above tells, or, when it ended while the daemon was stopped, recorded as it ended.
- **Another run that was running** (one whose supervisor is gone too, on Windows, with `supervise: false`): acron records it as aborted (`aborted`). If `retry.on` has `aborted`, it is retried.
- **Aborted runs and the state of the job**: a run is aborted because the daemon stopped, not because of its job. A job that runs again (on a schedule, or `once` before its time) takes its state from the run before the aborted one (OK if it succeeded, failing if it failed, idle if no other run). An aborted run is not told of as a failure, nor counted among the failures in a row. A `once` job past its time does not run again, and its work was cut off: it stays failing (to see to). Run it again with "Run now", or [mark it as handled](#marking-a-failure-as-handled-acknowledge). The latest runs and the run history show the aborted run as it is.

## Marking a failure as handled (acknowledge)

You can mark a failed job as handled without running it again ("Mark as handled" in the dashboard, `acron ack [-m note] <name>`, `POST /api/jobs/{name}/acknowledge`). It takes a failure you fixed by hand, or decided not to run again, off the jobs to see to. A `once` job stays paused and failing after its time, which is what it is most for.

- **What is marked**: the failure of the latest run of the job. The job stays failing (`failing`), and its records are not changed. It is no longer among the jobs to see to (the "To see to" of the overview and the summary page, the count of jobs in the header, the count in the menu bar of the app, the "to see to" on the heads of groups in the list, the order of the timeline)
- **When it fails again**: a run that fails after it puts the job among the jobs to see to again; a run that succeeds makes it `ok` as usual. One mark does not hide the failures that follow
- **Note**: you can add what was done, up to 500 characters. Which run was marked, by whom and when, with the note, show in the detail of the job, in `acron show`, and in `acknowledged` of `list_jobs` and `get_job`. In the list, the state gets a "handled" mark (`failing(ack)` in `acron ls`). The operation is in the audit log too (`acknowledge_job`, `unacknowledge_job`)
- **Taking it back**: "Undo" in the detail of the job, or `acron ack -undo <name>` (`DELETE /api/jobs/{name}/acknowledge`), puts the job among the jobs to see to again
- **What can be marked**: failing jobs only. Blocked (`blocked`) and overdue (`overdue`) are states that still go on, and cannot be marked. It needs the role write
- **API**: `acknowledged: false` of `list_jobs` gives the jobs to see to, without the failures marked as handled, and `true` only those. `counts.acknowledged`, and `acknowledged` of `status`, are the number of them, which `failing` counts too. With `sort: state`, they come after the jobs to see to, before the stopped ones
- **MCP**: it is not a tool, so that a model does not put failures out of sight: a person does it in the dashboard or the CLI

## Environment variables for jobs

A job (the check, the command, and `claude` of a prompt job) receives only some of the environment variables of the daemon. This is so that a token in the shell that ran `acron daemon` does not reach every job (including prompt jobs that receive items from outside).

- Always passed: `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `TZ`, `TERM`, `LANG`, `LANGUAGE`, `LC_*`, `XDG_*`, `SSH_AUTH_SOCK`, proxies (`HTTP_PROXY` and so on, in lowercase too), `CLAUDE_CONFIG_DIR`, `ACRON_CLAUDE`, `ACRON_HOME`, `ACRON_ADDR`, `ACRON_LANG`, `__CF_USER_TEXT_ENCODING` on macOS, and the system variables on Windows (`SystemRoot`, `USERPROFILE`, `APPDATA` and so on).
- For anything else, write the name in `env.pass` in `config.yaml`. A name that ends with `*` means all variables that start with that name.

```yaml
env:
  pass: [GH_TOKEN, AWS_*]   # an example. If you use claude with ANTHROPIC_API_KEY, write that too
  # inherit_all: true       # pass everything, as the earlier version did
```

- Names are case-sensitive (except on Windows).
- The variables of acron (`ACRON_JOB`, `ACRON_RUN_ID` and so on) are added separately.
- When the daemon starts, it writes the names of the variables it did not pass to `daemon.log` (not the values).
- After you change it, restart the daemon.
- A daemon that runs as an OS service (`acron install`) has only a few variables to begin with, such as `PATH`, `HOME`, `CLAUDE_CONFIG_DIR` and the locale ([Environment variables](install.md#environment-variables)). `env.pass` only chooses from the variables the daemon has.

## Run history

- For each run, acron records the state, trigger, times, exit code and reason in SQLite, and saves the output in `~/.acron/logs/<job ID>/<run ID>.log`.
- The output of one run (including the standard error of the check) is up to 10 MiB by default. You can change it with `log.max_size` in `config.yaml` (`50MiB`, `500KB` and so on; 64KiB or more, `0` for no limit). When it goes over, acron keeps the first half and the last half, and puts a line `== 12.3 MiB of output left out … ==` between them (it writes the last part when the run ends). It does not stop the process, and lets it run to the end. A run with output left out gets `output_truncated`, which shows in the output in the dashboard and in `acron logs`. The standard output of `claude -p` of a prompt job (`<run ID>.jsonl`) is kept apart within the same limit, with its middle left out when it goes over. The tool calls in the part left out are not counted (the log says so).
- Each job keeps its latest `history` runs (100 by default), newest first, with their output and input. You can change the default for all jobs, as in `history: 300` in `~/.acron/config.yaml`, and `history:` in the job file takes priority.
- Runs older than that are also kept for `history_days` days (7 by default) from when they started. acron deletes their output and input and keeps only the record (state, times, exit code, reason and so on), and deletes the record too after the days pass. A record is small, so even for a job that runs every minute you can go back 7 days in the timeline and the run history, and the files of output grow only by the number of runs. A run with its output deleted gets `output_pruned`. The output in the dashboard and `acron logs` say so, and `acron runs` shows `(output not kept)`. It cannot be rerun, because it has no input. You can change the default for all jobs, as in `history_days: 30` in `config.yaml` (`0` deletes runs outside the count at once, as before), and `history_days:` in the job file (1 to 366) takes priority.
- Even when runs go outside the count, acron keeps the **last successful run** and **the first of the failures in a row after it** (since when it is broken).
- Skipped runs do not count toward the number. acron keeps only the latest 20 of them, separately.
- The state of a job comes from its latest run (except while it is running, while it waits in the queue, and while it is paused). A job that waits in the queue is blocked if it cannot start, overdue if it is a `within` job past its deadline, and queued otherwise. A success means OK. A failure, a timeout or an abort means failing. A run stopped on purpose means stopped. To see how it was before that, use these:
  - `recent_runs`: the latest 5 runs (without skipped and queued ones). In the dashboard, the marks in "Latest" (a green circle is a success, a red ✕ a failure, a square a stop), and `RECENT` in `acron ls` (`o` success, `x` failure, `-` stop, `>` running). A click on a mark opens the output of that run.
  - `last_success`: the last successful run.
  - `consecutive_failures`: how many runs failed (timeouts included) after the last success. Stops, aborts and skips are not counted, and do not break the streak.
- You can go back through the runs that remain, newest first, with `list_runs` (`GET /api/jobs/{name}/runs`, `acron runs <name>`). You can filter by `status` (such as `failed,timeout`), and it returns `limit` runs at a time (30 by default, 100 at most). For the next page, pass `next_before` of the result as `before` (`acron runs -before <id> <name>`). `total` is the number of runs that remain and match the filter. The run history in the detail in the dashboard also has a filter by state (All, Failed, Success, Stopped, Skipped, No items) and "More".

- acron works out how long a job usually takes from its latest successful runs (up to 20): the median, and the length that 9 runs in 10 fit in (p90). It is the length from start to end, and does not include the wait in the queue. It shows once there is 1 success, and it is tentative (`tentative: true`) until 10 runs have gathered. It shows in `usual_duration` of a job (in `list_jobs`, and in `job` of `get_job`: `GET /api/jobs`, `GET /api/jobs/{name}`), `usual_duration` in `acron show`, and "Usual duration" in the detail in the dashboard and in "Next" on the page of the queue. For a running run, the dashboard shows "about 1m30s left", "longer than usual" when it passes p90, and "much longer than usual (it may be stuck)" when it passes the limit for the notification ("Does not end" in [Notifications of failures](notify.md)) (neither shows while the value is tentative). `running` in `acron show` says the same. For a successful run that ended, acron marks it in the run history as "longer than usual" when it passes the same limit as the notification, and as "shorter than usual" (it may have ended without doing anything) when it took less than a tenth of the median for a job that usually takes 1 minute or more (`duration_note`: `long` / `short` in the runs of `get_job` and `list_runs`, `acron runs` and `acron show`). The state stays success.
