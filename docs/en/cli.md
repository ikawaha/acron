# CLI

```
acron status            the state of the daemon and the list of jobs (exit code: 0 for fine, 1 when it cannot reach the daemon, 2 when the scheduler is stopped and the like)
acron ls                the list of jobs (-sort state|name|next_run|last_run, -r for reverse order, narrow down with -state failing,done, -tag a,b and -group g, -by group for each group)
acron create <name> -schedule "daily 03:00" -command ./backup.sh   create a job (-prompt, -workdir (the current directory by default), -tag a,b, -group g, -timeout 1h, -description, -allowed-tools, -paused)
acron create -f job.yaml      create a job from a file of the same form as a job file
acron fmt [-w] [-no-workdir] [file|dir ...]   check the files of jobs and groups, and print the files whose form differs (-w rewrites them, -no-workdir does not look for a missing workdir)
acron show <name>       the definition of a job and its latest runs
acron logs <name>       the output of the latest run (choose with -run <id>)
acron runs <name>       the runs that are kept, newest first (narrow down with -status failed,timeout, -limit n, -before <id> to go on)
acron groups            the list of groups (slots, rules, next start, jobs, waiting)
acron queue             the queue (the order of the runs that wait and why, the time waited, the deadline) and the runs that take slots (narrow down with -tag a,b and -group g)
acron tool-errors       the calls of tools that failed in prompt runs, those that failed in the most runs first (narrow down with -job, -tool and -since 24h; -l lists each call, the latest first, -before <id> to go on)
acron events            the latest notices (failures, failures going on, recovery, runs that cannot start, runs that do not end, files that cannot be used)
acron run|pause|resume|cancel|rm <name>
acron stop [-keep]      stop the daemon and the runs going on (-keep leaves the runs going under their supervisors, for the next daemon to take back); with acron restart, the runs go on
acron ui [-logout] [-compact]  open the dashboard (-logout ends the logins of all browsers, -compact shows the summary page in a narrow window)
acron raycast           import the extension of the summary into Raycast (macOS, Node.js 22 or later; import it again after an update of acron; raycast.md)
acron run -dry-run <name>     without running the main process, check whether it waits, what the check finds and the input it passes
acron items <name>      the items of the check (-status done|failed|dead, -reset to forget, -keys a,b)
acron rerun <name> <run-id>   run a past run again with the input of that run (-force does not wait for a slot)
acron ack [-m note] <name>    mark a failure as handled: off the jobs to see to without running it again, until it fails again (-undo takes it back)
acron pause|resume -tag a,b | -group g | -state s | -all   many jobs at once, those that match the filter (after a confirmation. -y skips it. -stop of pause stops the running runs too)
acron daemon            run the daemon in the foreground
acron login [-read] <server URL>   log in to the acron of a server in a browser (a server with server.oidc; then the commands of jobs with ACRON_SERVER=<URL> go to it)
acron logout [<server URL>]        take back the login to a server
```

The output of jobs, and the items and errors of checks, may hold text from outside. When the CLI prints to a terminal, it turns the control characters in them (escape sequences, a lone `\r`, characters that change the direction of text and the like) into a visible form such as `\x1b` or `‮`. This keeps them from rewriting the display of the terminal or making the terminal do something. To a file or a pipe, it prints them as they are (`acron logs <name> > out.log` is the output itself).
