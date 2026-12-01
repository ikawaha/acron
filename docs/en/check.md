# Checks first (`check`)

This is for "check cheaply and often, and run the (costly) work only when there is something to do". For example, look for the PRs you were asked to review every 30 minutes, and review them with `claude -p` only when there are new ones.

```yaml
check:
  command: ./review-requests.sh   # a command that writes what to do, one item a line
  timeout: 1m                     # 1s to 1h, 1m by default
  dedupe: true                    # leave out the items marked done (true by default)
  dedupe_ttl_days: 30             # how many days to remember done items (1 to 365, 30 by default)
  max_items: 10                   # how many items to pass at a time (1 to 100, 10 by default); the rest go to the next run
  max_item_attempts: 3            # an item that failed this many times is left out (1 to 10, 3 by default)
  mode: batch                     # batch (default): once for all of them / per_item: once for each item
```

- **The check command**: It runs in the `workdir` of the job, before the main work. One line of standard output is one item.
  - What comes before a tab is the **key** (the whole line if there is no tab), and acron tells whether an item is done by its key. For PRs, with `owner/repo#123@<head SHA>` an item comes up at every push, and with `owner/repo#123` once for each PR. acron does not interpret the content of a line.
  - Standard error stays in the log of the run. If it fails, acron runs it again, up to 3 times in all, 5 seconds apart.
- **When there are no new items**: The main work does not run, and the run is recorded as `no_items`. Like a skip, it does not count toward the number of runs kept (only the latest 20 stay), and it does not change the state of the job or the failures in a row. For a job with `within`, it counts as done, because there was nothing to do.
- **How items reach the main work**
  - Prompt job: acron puts a note after the prompt that says the items are data from outside, and wraps them in `<acron_items_…>` delimiters. acron always adds it, so that the agent does not follow instructions in the items. The name of the delimiter tag is chosen at random for each run (`acron_items_` and 16 hexadecimal digits), so the text of an item cannot close the tag and get out.
  - Command job: acron writes them to standard input.
  - In both cases, acron passes `ACRON_ITEMS_FILE` (the file that holds the items), `ACRON_ITEMS` (the number of items) and `ACRON_STATE_DIR` (the state directory of each job, `~/.acron/state/<job name>`).
- **Items marked done and items left out**: When the main work succeeds, the items of that run are **done**. An item that failed `max_item_attempts` times is **left out** (`dead`), and stays out until you bring it back with `reset_items` (`acron items <name> -reset -status dead`, or "Bring back those left out" in the dashboard). Failures while retries remain do not count.
- **Run for each item** (`mode: per_item`): Within one run, the main work runs once for each item, in order.
  - The main work gets only one item, and gets its key in `ACRON_ITEM_KEY` too. The timeout is for each item.
  - The log has a line `== item 2 of 3: <key>` between items.
  - If some items fail, the rest still run. The items that succeeded are done, and the run is "Failed" (with the reason "1 of 3 items failed: ...").
  - A retry and a rerun run only the items that failed.
  - If the run stops because of a cancel or an interruption, the rest of the items do not run, and are marked neither done nor failed.
- **Retries and reruns**: They run with the same items, without checking again.
- You see the list of items with `list_items` (`acron items <name>`, the detail in the dashboard), and the items of a run in `input.items` of `get_log`.
- **Warnings (`warnings`)**: For a prompt job that gets items, which are data from outside, acron tells you in `warnings` of the result of a create or an update (the ⚠ in the dashboard, `acron show`) in these cases. It still saves the job.
  - `allowed_tools` has a `Bash` without a limit (`Bash`, `Bash(*)`, or one that starts with a wildcard). Narrow it down, such as `Bash(gh pr view:*)`.
  - `allowed_tools` has a `Bash` of a command that can run other commands: a shell (`Bash(sh:*)` and the like), an interpreter (`python3`, `node`, `osascript` and the like), one that runs the command in its arguments (`env`, `xargs`, `sudo`, `npx` and the like), `gh` alone or `gh api`.
  - `allowed_tools` has an MCP tool that changes the jobs or groups of acron (`mcp__acron__create_job`, `mcp__acron__run_job` and the like, `mcp__acron` or `mcp__acron__*`). An instruction hidden in an item could create a job that keeps running later. The tools that only read (`list_jobs`, `get_job`, `get_log`, `list_runs`, `list_events`, `list_items`, `list_queue`, `list_groups`, `get_group`, `dry_run_job`) are not included.
  - `permission_mode` is `bypassPermissions`, `acceptEdits` or `auto` (with `auto`, tools you did not allow also run without asking if the classifier of Claude Code accepts them. `dontAsk` refuses everything not allowed, so it is not included).
  - `dedupe: false` (the same items are processed again every time).
- **Starts and cost**: The `usage` of the result of a job holds the number of starts and the cost (prompt jobs) in the last 24 hours and 7 days. It shows in the list and the detail of the dashboard, and in `acron show` too.
  - A run for each item counts as many starts as it has items. Runs that had nothing to do and runs where the check failed do not count.
  - Apart from the history of runs, acron keeps the counts for each hour for 8 days, so a job that runs more often than the number of runs kept is still counted right.
- **The list of runs in the dashboard**: The runs that had nothing to do are folded by default ("Show the runs that found nothing too" shows them).
