package design

import . "goa.design/goa/v3/dsl"

// RequiredAttribute defines an attribute and marks it as required, so that a
// definition reads attribute by attribute instead of with a separate Required
// list.
func RequiredAttribute(name string, args ...any) {
	Attribute(name, args...)
	Required(name)
}

// jobNameDSL is the pattern and an example of a job name.
// toolCallDesc tells a call of a tool, as the denied calls and the failed
// calls are told.
const toolCallDesc = "The call, as Tool(argument) in the form of the rules of allowed_tools: the command of Bash, the file of Read or Edit, the URL of WebFetch, or else the input as JSON, on one line, the argument cut to 200 characters"

var jobNameDSL = func() {
	Pattern(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	Example("daily-report")
}

// timeDSL is the format and an example of a time.
var timeDSL = func() {
	Format(FormatDateTime)
	Example("2026-11-26T09:00:00+09:00")
}

// Descriptions of job attributes, shared by the payloads and the results.
const (
	scheduleDesc        = "When the job runs, as a type and its fields: {type: weekdays, at: [09:00]} runs Monday to Friday at 9:00. A once schedule runs one time: the job is then paused and kept with its runs, so it can be run again with run_job, or given a new time with update_job and then resume_job"
	kindDesc            = "prompt runs the prompt with the claude CLI (claude -p); command runs a shell command"
	promptDesc          = "Prompt for kind=prompt. It runs unattended in a new session, so make it self-contained: say what to do, where, and where to write the result"
	commandDesc         = "Shell command for kind=command (/bin/sh -c, or cmd /C on Windows)"
	workdirDesc         = "Absolute path of the working directory"
	allowedToolsDesc    = "kind=prompt: tools the run may use without asking, as for claude --allowedTools (e.g. Read, Edit, Bash(git log:*)). Nobody can answer permission prompts in an unattended run, so a tool that asks and is not listed here is denied: the run records the call in denied_calls, and is recorded as denied only with on_denied fail. This adds to what Claude Code allows anyway (read-only commands, its settings); it does not limit the run: use disallowed_tools or tools for that"
	disallowedToolsDesc = "kind=prompt: tools the run cannot use at all, as for claude --disallowedTools (e.g. Bash, Edit, Bash(git push:*))"
	toolsDesc           = "kind=prompt: the only built-in tools the run has, as for claude --tools (e.g. Read, Grep); an empty list for none (MCP tools only). Omit for the default set"
	permissionModeDesc  = "kind=prompt: claude --permission-mode (default, acceptEdits, plan, ...); omit for the default"
	modelDesc           = "kind=prompt: claude --model; omit for the default"
	timeoutDesc         = "Stop the run after this many minutes"
	tagsDesc            = "Labels to find the job by, such as backup or a project; each 1 to 64 characters of any script, without spaces or commas. They do not change how the job runs"
	groupsDesc          = "Groups the job is in, e.g. the server it calls: a run waits until it can take weight slots in each of them"
	weightDesc          = "Number of slots a run takes in each group of the job; give a heavy job more"
	minGapDesc          = "At least this long from a start of a run of the group to the next start, such as 30s or 2m; omit for none"
	cooldownDesc        = "At least this long from the end of a run of the group to the next start, such as 1m; omit for none"
	queueDesc           = "strict: a run waiting for the group keeps the later runs of the group waiting; backfill: later runs take free slots meanwhile, until the waiting one waited starve_after (or half its max_wait)"
	starveAfterDesc     = "backfill: a run that waited this long is no longer overtaken, such as 30m"
	historyDesc         = "How many runs of the job to keep, with their output, besides the latest success and the first failure of the failures in a row, which are kept as well; skipped runs are kept apart, the latest 20. By default the history of ~/.acron/config.yaml, 100 unless it says otherwise. The runs past it are kept without their output and input for history_days"
	historyDaysDesc     = "For how many days to keep the runs of the job older than its history, without their output and input: their records tell the timeline and the history, and a rerun of them is not possible. By default the history_days of ~/.acron/config.yaml, 7 unless it says otherwise (0 there keeps none)"
	notifyDesc          = "Whether acron tells of the failures of the job (an event in list_events, a notification of the OS, the dashboard, the notify command); true by default"
	retryDesc           = "Run again a run that failed, up to max_attempts runs in all; omit for never. Only the last attempt is told of (events, notifications). A job of a within schedule takes none: its schedule has retry_after. The run gets ACRON_ATTEMPT and ACRON_RETRY_OF (the first run) to check what an earlier attempt left done"
	blackoutDesc        = "Windows in which no run starts, such as [\"02:00-04:00\", \"mon-fri 12:00-13:00\", \"23:00-01:00\"]: HH:MM-HH:MM after the days if any (a window whose end is not after its start goes on into the next day; 24:00 is the end of a day). A run due in one waits until it is over (and is skipped past max_wait); a running run goes on; run with force does not wait. The deadline of a within job in one comes forward to its start. Windows that cover all the time, or on a within job go on as long as within, are rejected"
	sandboxDesc         = "kind=prompt: run the commands of the Bash tool in the sandbox of Claude Code (macOS; Linux with bubblewrap and socat; not Windows), so that what allowed_tools lets run stays in it: the commands read the home directory only in the workdir, read and write, write only in the workdir and write, and connect only to the hosts of network; they never read or write the data of acron nor the settings of Claude Code, even outside the home directory. They cannot leave the sandbox, and the run fails rather than run without it. Claude itself, its other tools (Read, Edit: those stay in the workdir by the permissions of Claude Code) and the MCP servers are outside it. {} for the defaults; omit for none"
	checkDesc           = "Find what to do before each run: a command writes the items, one a line, and the job runs only with new ones (up to max_items), which it gets (a prompt job after its prompt, marked as data from outside; a command job on stdin; both in ACRON_ITEMS_FILE). An item is done when a run with it succeeds, and dead after max_item_attempts failed runs. A run again or a rerun takes the same items without checking again. Omit for none"
	onDeniedDesc        = "kind=prompt: what a tool denied does to a run. warn (the default): the run ends as claude says, which may have done the work another way or told that it could not; the denied calls are kept in denied_calls, and a denied event is recorded when a run is denied calls the run before was not. fail: the run is recorded as denied, a failure, and is not run again. To keep a tool from the run without the warnings, put it in disallowed_tools"
	notifyOnDesc        = "The runs to tell of besides the failures, by the notifications of the OS and the notify command (not recorded as events): started when a run starts its process, finished when a run that started ends, with ACRON_STATUS (each attempt of a retry; a skipped run or one whose check found nothing is not told of). Not with notify false"
	notifyCommandDesc   = "A shell command run when the job begins to fail, keeps failing (a reminder) or recovers, and on the runs of notify_on, instead of notify.command of ~/.acron/config.yaml; it reads the event from environment variables such as ACRON_EVENT, ACRON_JOB and ACRON_TEXT. Omit to use the one of config.yaml"
	interruptibleDesc   = "Whether a pause with stop_running may stop its running run (SIGTERM, then SIGKILL after stop_grace); false by default, so that a pause lets a run end. cancel_job stops a run whatever this says"
	spreadDesc          = "How far after the times of its schedule its runs may come, in whole minutes up to 24h, such as 15m: each run comes the same offset after its time, below spread, which the name of the job sets (as H of Jenkins), so that jobs of the same schedule do not all start at once. Not for a within or once schedule. Omit for none"
	stopGraceDesc       = "How long a run that is stopped (canceled, paused with stop_running, timed out, or the daemon stops) has from SIGTERM to SIGKILL, to clean up, such as 30s; from 1s to 1m, 10s by default"
	stopRunningDesc     = "Also stop the running run of an interruptible job (SIGTERM, then SIGKILL after its stop_grace), recorded as aborted; the runs of the other jobs go on"
	maxWaitDesc         = "How long a run may wait for the slots of its groups, such as 20m; past it, the run is skipped. Runs with the nearest end of max_wait start first. Omit for no limit"
	maxConcurrentDesc   = "Number of slots of the group: the runs of its jobs that run at a time take at most this many"
	versionDesc         = "Version of the definition of the job; it changes whenever the definition changes, also by an edit of its file. Give it to update to make sure the change is based on what was read"
	catchUpDesc         = "What to do with runs missed while the machine slept or the daemon was down: once runs once on recovery, skip skips them"
)

var kindDSL = func() { Enum("prompt", "command") }

// stateDSL lists the job states, from the ones that need attention: the
// order of sort=state.
var stateDSL = func() {
	Enum("failing", "blocked", "overdue", "stopped", "running", "queued", "ok", "idle", "paused", "done")
}

// groupNameDSL is the pattern and an example of a group name.
var groupNameDSL = func() {
	Pattern(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	Example("example-api")
}

var catchUpDSL = func() { Enum("once", "skip") }

var timeoutDSL = func() {
	Minimum(1)
	Maximum(1440)
}
