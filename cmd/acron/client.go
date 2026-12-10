package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	goahttp "goa.design/goa/v3/http"
	"golang.org/x/text/width"

	genjobsclient "github.com/ikawaha/acron/gen/http/jobs/client"
	genlocalclient "github.com/ikawaha/acron/gen/http/local/client"
	genjobs "github.com/ikawaha/acron/gen/jobs"
	genlocal "github.com/ikawaha/acron/gen/local"
	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// localHost is the host of the requests sent over the socket, which the
// daemon does not check.
const localHost = "acron"

// daemonHTTP returns what sends requests to the daemon, and the host to
// send them to. Where there is the socket, it is used, with no token: a
// process that listens on the TCP port before the daemon does gets nothing.
// On Windows, the requests go to the TCP address with the token.
// timeout 0 is no limit.
func daemonHTTP(cfg *config.Config, timeout time.Duration) (goahttp.Doer, string, error) {
	if !localsock.Supported {
		return nil, "", errNoSocket
	}
	path := cfg.SocketPath()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return localsock.Dial(ctx, path)
	}}
	return &http.Client{Timeout: timeout, Transport: tr}, localHost, nil
}

// errNoSocket tells that this system has no socket for the CLI to reach the
// daemon on, which acron needs: the daemon runs on macOS, Linux and
// Windows. The CLI still works with the acron of a server (acron login,
// ACRON_SERVER).
var errNoSocket = errors.New("acron runs its daemon on macOS, Linux and Windows only: this system has no socket for the CLI to reach the daemon on (the acron of a server works: acron login, ACRON_SERVER)")

// newClient returns a client of the daemon, using the generated HTTP client.
func newClient(cfg *config.Config) (*genjobs.Client, error) {
	return newClientWith(cfg, goahttp.RequestEncoder)
}

// newClientWith is newClient with the encoder of the request bodies.
func newClientWith(cfg *config.Config, enc func(*http.Request) goahttp.Encoder) (*genjobs.Client, error) {
	doer, host, err := apiHTTP(cfg, 30*time.Second)
	if err != nil {
		return nil, err
	}
	c := genjobsclient.NewClient("http", host, doer, enc, goahttp.ResponseDecoder, false)
	return genjobs.NewClient(c.List(), c.Get(), c.Create(), c.Update(), c.Delete(), c.Pause(), c.Resume(), c.Acknowledge(), c.Unacknowledge(), c.PauseJobs(), c.ResumeJobs(), c.Run(),
		c.Rerun(), c.DryRun(), c.ListItems(), c.ResetItems(), c.Cancel(), c.Log(), c.ListRuns(), c.ListToolErrors(), c.ListQueue(), c.ListTimeline(), c.ListGroups(), c.GetGroup(), c.CreateGroup(), c.UpdateGroup(), c.DeleteGroup(), c.ListEvents(), c.Audit(),
		c.PreviewSchedule(), c.Status()), nil
}

// explain turns connection errors into a hint to start the daemon.
func explain(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("cannot reach the daemon (start it with `acron start` or `acron daemon`): %w", err)
	}
	return err
}

func cmdList(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	sort := fs.String("sort", "state", "order: state, name, next_run or last_run")
	desc := fs.Bool("r", false, "reverse the order")
	state := fs.String("state", "", "list only these states, comma separated (failing,blocked,overdue,running,queued,ok,idle,paused,done)")
	tag := fs.String("tag", "", "list only the jobs with all these tags, comma separated")
	group := fs.String("group", "", "list only the jobs in this group")
	by := fs.String("by", "", "group: list the jobs under each of their groups")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *by != "" && *by != "group" {
		return fmt.Errorf("-by %q: use -by group", *by)
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	p := &genjobs.ListPayload{Sort: *sort}
	if *desc {
		p.Order = new(string)
		*p.Order = "desc"
	}
	if *state != "" {
		p.State = strings.Split(*state, ",")
	}
	if *tag != "" {
		p.Tag = strings.Split(*tag, ",")
	}
	if *group != "" {
		p.Group = group
	}
	jobs, ferrs, err := listAll(c, p)
	if err != nil {
		return explain(err)
	}
	if *by == "group" {
		groups, err := c.ListGroups(context.Background())
		if err != nil {
			return explain(err)
		}
		printByGroup(jobs, groups)
	} else {
		printJobs(jobs)
	}
	printFileErrors(ferrs)
	return nil
}

// printByGroup lists the jobs under each of their groups, in the order of
// the list; a job in two groups is under both.
func printByGroup(jobs []*genjobs.Job, groups *genjobs.GroupList) {
	var none []*genjobs.Job
	in := map[string][]*genjobs.Job{}
	for _, j := range jobs {
		if len(j.Groups) == 0 {
			none = append(none, j)
		}
		for _, g := range j.Groups {
			in[g] = append(in[g], j)
		}
	}
	first := true
	section := func(title string, js []*genjobs.Job) {
		if len(js) == 0 {
			return
		}
		if !first {
			fmt.Fprintln(stdout)
		}
		first = false
		fmt.Fprintln(stdout, title)
		printJobs(js)
	}
	for _, g := range groups.Groups {
		title := fmt.Sprintf("== %s (%d/%d slots in use", g.Name, g.InUse, g.MaxConcurrent)
		if len(g.Waiting) > 0 {
			title += fmt.Sprintf(", %d waiting", len(g.Waiting))
		}
		section(title+")", in[g.Name])
	}
	for _, name := range groups.Undefined {
		section("== "+name+" (not defined: its jobs wait until it is)", in[name])
	}
	section("== no group", none)
	if first {
		fmt.Fprintln(stdout, "no jobs")
	}
}

// listAll reads every page of the list, with the job files that cannot be used.
func listAll(c *genjobs.Client, p *genjobs.ListPayload) ([]*genjobs.Job, []*genjobs.FileError, error) {
	limit := 500
	p.Limit = &limit
	var jobs []*genjobs.Job
	for {
		res, err := c.List(context.Background(), p)
		if err != nil {
			return nil, nil, err
		}
		jobs = append(jobs, res.Jobs...)
		if len(res.Jobs) == 0 || len(jobs) >= res.Total {
			return jobs, res.FileErrors, nil
		}
		p.Offset = len(jobs)
	}
}

// printFileErrors tells, on stderr, of the job files that cannot be used.
func printFileErrors(errs []*genjobs.FileError) {
	if len(errs) == 0 {
		return
	}
	fmt.Fprintf(stderr, "\n%d job file(s) cannot be used (a job that ran before keeps its last good definition):\n", len(errs))
	for _, e := range errs {
		fmt.Fprintf(stderr, "  %s: %s\n", e.File, e.Error)
	}
}

// unhealthy is the exit code of acron status when the daemon answers but
// does not work: its scheduler is stuck, or it cannot answer the status
// (its database). 1 is for a daemon that cannot be reached.
const unhealthy = 2

// exitError ends the command with code, after telling err.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func cmdStatus(cfg *config.Config, _ []string) error {
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	st, err := c.Status(context.Background())
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return explain(err)
		}
		return &exitError{unhealthy, fmt.Errorf("the daemon answers, but cannot tell its status: %w", err)}
	}
	tz := st.Timezone
	if tz == "" {
		tz = "local time of the system"
	}
	fmt.Fprintf(stdout, "acron %s at %s (since %s, data %s, timezone %s)\n", st.Version, cfg.BaseURL(), shortTime(st.StartedAt), st.Home, tz)
	failing := fmt.Sprint(st.Failing)
	if st.Acknowledged > 0 {
		failing += fmt.Sprintf(" (%d acknowledged)", st.Acknowledged)
	}
	fmt.Fprintf(stdout, "jobs %d, running %d, failing %s, paused %d\n\n", st.Jobs, st.Running, failing, st.Paused)
	for _, w := range st.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w.Message)
	}
	for _, b := range st.Blocked {
		fmt.Fprintf(stderr, "warning: run #%d of %s cannot start: %s; %s\n", b.RunID, b.Job, b.Reason, blockedFix(b.Wait))
	}
	if len(st.Warnings) > 0 || len(st.Blocked) > 0 {
		fmt.Fprintln(stderr)
	}
	jobs, ferrs, err := listAll(c, &genjobs.ListPayload{Sort: "state"})
	if err != nil {
		return explain(err)
	}
	printJobs(jobs)
	printFileErrors(ferrs)
	for _, w := range st.Warnings {
		if w.Kind == "scheduler_stalled" {
			return &exitError{unhealthy, errors.New("the scheduler is stuck: no job starts")}
		}
	}
	return nil
}

func printJobs(jobs []*genjobs.Job) {
	if len(jobs) == 0 {
		fmt.Fprintln(stdout, "no jobs")
		return
	}
	tagged := slices.ContainsFunc(jobs, func(j *genjobs.Job) bool { return len(j.Tags) > 0 })
	rows := [][]string{{"STATE", "NAME", "SCHEDULE", "NEXT", "RECENT", "LAST OK"}}
	if tagged {
		rows[0] = append(rows[0], "TAGS")
	}
	for _, j := range jobs {
		next := "-"
		if j.NextRunAt != nil {
			next = shortTime(*j.NextRunAt)
		}
		lastOK := "-"
		if j.LastSuccess != nil {
			lastOK = shortTime(j.LastSuccess.StartedAt)
		}
		state := j.State
		if j.Acknowledged != nil {
			state += "(ack)" // failing, but seen to
		}
		row := []string{state, j.Name, j.ScheduleText, next, recentMarks(j.RecentRuns), lastOK}
		if tagged {
			row = append(row, strings.Join(j.Tags, ","))
		}
		rows = append(rows, row)
	}
	printTable(rows)
}

// printTable prints rows in aligned columns. Unlike tabwriter, it counts
// the wide characters of Japanese (the schedules in words) as two columns.
func printTable(rows [][]string) {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], displayWidth(c))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-displayWidth(c)+2))
			}
		}
		fmt.Fprintln(stdout, b.String())
	}
}

func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

// scheduleFields writes a schedule as its type and fields, as in a job file:
// type: weekly, days: [mon, thu], at: [09:00].
func scheduleFields(s *genjobs.Schedule) string {
	f := []string{"type: " + s.Type}
	if s.Interval != nil {
		f = append(f, "interval: "+*s.Interval)
	}
	if len(s.Days) > 0 {
		f = append(f, "days: ["+strings.Join(s.Days, ", ")+"]")
	}
	if s.Day != nil {
		f = append(f, fmt.Sprintf("day: %d", *s.Day))
	}
	if len(s.At) > 0 {
		f = append(f, "at: ["+strings.Join(s.At, ", ")+"]")
	}
	if s.Expr != nil {
		f = append(f, fmt.Sprintf("expr: %q", *s.Expr))
	}
	if s.Timezone != nil {
		f = append(f, "timezone: "+*s.Timezone)
	}
	for _, kv := range []struct {
		k string
		v *string
	}{{"within", s.Within}, {"min_interval", s.MinInterval}, {"anchor", s.Anchor}, {"retry_after", s.RetryAfter}} {
		if kv.v != nil {
			f = append(f, kv.k+": "+*kv.v)
		}
	}
	return strings.Join(f, ", ")
}

func cmdShow(cfg *config.Config, args []string) error {
	name, err := oneName(args)
	if err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	d, err := c.Get(context.Background(), &genjobs.GetPayload{Name: name, Runs: 10})
	if err != nil {
		return explain(err)
	}
	j := d.Job
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "name\t%s\n", j.Name)
	if j.Description != nil {
		fmt.Fprintf(w, "description\t%s\n", *j.Description)
	}
	fmt.Fprintf(w, "state\t%s\n", j.State)
	if a := j.Acknowledged; a != nil {
		fmt.Fprintf(w, "acknowledged\t#%d by %s at %s%s\n", a.RunID, a.By, shortTime(a.At), notePart(a.Note))
	}
	for _, warn := range j.Warnings {
		fmt.Fprintf(w, "warning\t%s\n", warn)
	}
	if u := j.Usage; u != nil {
		cost := ""
		if u.CostUsd7d > 0 {
			cost = fmt.Sprintf(" ($%.2f / $%.2f)", u.CostUsd24h, u.CostUsd7d)
		}
		fmt.Fprintf(w, "started\t%d in 24h, %d in 7d%s\n", u.Runs24h, u.Runs7d, cost)
	}
	if du := j.UsualDuration; du != nil {
		if du.Tentative {
			fmt.Fprintf(w, "usual_duration\tabout %s (tentative: from %s)\n", secText(du.MedianSeconds), plural(du.Runs, "successful run"))
		} else {
			fmt.Fprintf(w, "usual_duration\tusually %s, 9 runs in 10 within %s (from the latest %d successful runs)\n", secText(du.MedianSeconds), secText(du.P90Seconds), du.Runs)
		}
	}
	// The running run, which a queued one may come before.
	if i := slices.IndexFunc(d.Runs, func(r *genjobs.Run) bool { return r.Status == "running" }); i >= 0 {
		fmt.Fprintf(w, "running\tfor %s%s\n", since(d.Runs[i].StartedAt, time.Now()), runningNote(d.Runs[i].StartedAt, j.UsualDuration, time.Now()))
	}
	if j.FileError != nil {
		fmt.Fprintf(w, "file_error\t%s (runs with its last good definition)\n", *j.FileError)
	}
	fmt.Fprintf(w, "schedule\t%s\n", j.ScheduleText)
	if j.ScheduleSource != nil {
		fmt.Fprintf(w, "\tthe file writes %q\n", *j.ScheduleSource)
	} else {
		fmt.Fprintf(w, "\t%s\n", scheduleFields(j.Schedule))
	}
	for i, t := range j.NextRuns {
		label := ""
		if i == 0 {
			label = "next"
		}
		fmt.Fprintf(w, "%s\t%s\n", label, shortTime(t))
	}
	if j.QueueReason != nil {
		fmt.Fprintf(w, "waiting\t%s\n", *j.QueueReason)
	}
	if j.QueueDeadline != nil && j.Schedule.Type != "within" {
		fmt.Fprintf(w, "\tskipped if not started by %s (max_wait)\n", shortTime(*j.QueueDeadline))
	}
	if j.Deadline != nil {
		note := "the next run is due by then"
		if j.State == "overdue" {
			note = "past it: the run starts before the others"
		}
		fmt.Fprintf(w, "deadline\t%s (%s)\n", shortTime(*j.Deadline), note)
	}
	if j.MaxWait != nil {
		fmt.Fprintf(w, "max_wait\t%s\n", *j.MaxWait)
	}
	if len(j.Blackout) > 0 {
		fmt.Fprintf(w, "blackout\t%s\n", strings.Join(j.Blackout, ", "))
	}
	if j.Check != nil {
		dedupe := "keeps the items done"
		if !*j.Check.Dedupe {
			dedupe = "takes the items every time"
		}
		each := ""
		if j.Check.Mode != nil && *j.Check.Mode == "per_item" {
			each = ", the job once for each"
		}
		fmt.Fprintf(w, "check\t%s\n\tup to %d items a run%s, %s; see `acron items %s`\n", j.Check.Command, *j.Check.MaxItems, each, dedupe, j.Name)
	}
	if j.Retry != nil {
		fmt.Fprintf(w, "retry\tup to %d runs, waiting %s and doubling, on %s\n", *j.Retry.MaxAttempts, *j.Retry.Backoff, strings.Join(j.Retry.On, ", "))
	}
	if len(j.Groups) > 0 {
		fmt.Fprintf(w, "groups\t%s (weight %d)\n", strings.Join(j.Groups, ", "), j.Weight)
	}
	if j.Interruptible != nil && *j.Interruptible {
		grace := ""
		if j.StopGrace != nil {
			grace = ", stop_grace " + *j.StopGrace
		}
		fmt.Fprintf(w, "interruptible\ta pause with -stop stops its running run%s\n", grace)
	}
	if len(j.Tags) > 0 {
		fmt.Fprintf(w, "tags\t%s\n", strings.Join(j.Tags, ", "))
	}
	if j.LastSuccess != nil {
		fmt.Fprintf(w, "last ok\t%s (#%d)\n", shortTime(j.LastSuccess.StartedAt), j.LastSuccess.ID)
	}
	if j.ConsecutiveFailures > 0 {
		fmt.Fprintf(w, "\t%d failure(s) in a row since\n", j.ConsecutiveFailures)
	}
	if j.History != nil {
		fmt.Fprintf(w, "history\tkeeps %d runs\n", *j.History)
	}
	if j.HistoryDays != nil {
		fmt.Fprintf(w, "history_days\tkeeps the older runs for %d days, without their output\n", *j.HistoryDays)
	}
	switch {
	case j.Notify != nil && !*j.Notify:
		fmt.Fprintln(w, "notify\tdoes not tell of its failures")
	case len(j.NotifyOn) > 0:
		fmt.Fprintf(w, "notify_on\ttells of the runs %s, besides the failures\n", strings.Join(j.NotifyOn, " and "))
	}
	fmt.Fprintf(w, "kind\t%s\n", j.Kind)
	fmt.Fprintf(w, "workdir\t%s\n", j.Workdir)
	if len(j.AllowedTools) > 0 {
		fmt.Fprintf(w, "allowed_tools\t%s\n", strings.Join(j.AllowedTools, ", "))
	}
	if len(j.DisallowedTools) > 0 {
		fmt.Fprintf(w, "disallowed_tools\t%s\n", strings.Join(j.DisallowedTools, ", "))
	}
	if j.DefaultTools != nil && !*j.DefaultTools {
		tools := strings.Join(j.Tools, ", ")
		if tools == "" {
			tools = "(none: MCP tools only)"
		}
		fmt.Fprintf(w, "tools\t%s\n", tools)
	}
	if sb := j.Sandbox; sb != nil {
		for _, line := range sandboxLines(sb) {
			fmt.Fprintf(w, "%s\n", line)
		}
	}
	if j.OnDenied != nil && *j.OnDenied == "fail" {
		fmt.Fprintln(w, "on_denied\tfail: a tool denied fails the run")
	}
	fmt.Fprintf(w, "timeout\t%dm\n", j.TimeoutMinutes)
	fmt.Fprintf(w, "catch_up\t%s\n", j.CatchUp)
	w.Flush()
	if j.Prompt != nil {
		fmt.Fprintf(stdout, "\nprompt:\n%s\n", indent(*j.Prompt))
	}
	if j.Command != nil {
		fmt.Fprintf(stdout, "\ncommand:\n%s\n", indent(*j.Command))
	}
	if len(d.Runs) > 0 {
		fmt.Fprintln(stdout, "\nruns:")
		printRunRows(d.Runs)
	}
	return nil
}

// printRunRows prints runs a line each: ID, start, status, duration,
// trigger, exit code, and the cost and error.
func printRunRows(runs []*genjobs.Run) {
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, r := range runs {
		code := ""
		if r.ExitCode != nil {
			code = fmt.Sprintf("exit %d", *r.ExitCode)
		}
		msg := ""
		if r.Error != nil {
			msg = *r.Error
		}
		if r.CostUsd != nil {
			msg = strings.TrimSpace(fmt.Sprintf("$%.3f %s", *r.CostUsd, msg))
		}
		switch deref(r.DurationNote) {
		case "long":
			msg = strings.TrimSpace("much longer than usual " + msg)
		case "short":
			msg = strings.TrimSpace("much shorter than usual " + msg)
		}
		if r.Missed != nil {
			missed := fmt.Sprintf("for %d missed times since %s", *r.Missed, shortTime(deref(r.MissedSince)))
			if *r.Missed == 1 {
				missed = "for the missed time of " + shortTime(deref(r.MissedSince))
			}
			msg = strings.TrimSpace(missed + " " + msg)
		}
		if r.OutputPruned != nil && *r.OutputPruned {
			msg = strings.TrimSpace(msg + " (output not kept)")
		}
		trigger := r.Trigger
		if r.Attempt > 1 {
			trigger = fmt.Sprintf("%s %d", trigger, r.Attempt)
		}
		fmt.Fprintf(w, "  #%d\t%s\t%s\t%ds\t%s\t%s\t%s\n", r.ID, shortTime(r.StartedAt), r.Status, r.DurationSec, trigger, code, msg)
	}
	w.Flush()
}

func cmdRuns(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("runs", flag.ContinueOnError)
	status := fs.String("status", "", "list only the runs in these statuses, comma separated (failed,timeout,success,skipped,...)")
	limit := fs.Int("limit", 30, "how many runs, from 1 to 100")
	before := fs.Int64("before", 0, "list only the runs older than this run ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name, err := oneName(fs.Args())
	if err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	p := &genjobs.ListRunsPayload{Name: name, Limit: *limit}
	if *status != "" {
		p.Status = strings.Split(*status, ",")
	}
	if *before > 0 {
		p.Before = before
	}
	res, err := c.ListRuns(context.Background(), p)
	if err != nil {
		return explain(err)
	}
	if len(res.Runs) == 0 {
		fmt.Fprintln(stdout, "no runs")
		return nil
	}
	printRunRows(res.Runs)
	if res.NextBefore != nil {
		fmt.Fprintf(stderr, "\n%d of %d runs; older ones: acron runs -before %d %s\n", len(res.Runs), res.Total, *res.NextBefore, name)
	}
	return nil
}

func cmdLogs(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	run := fs.Int64("run", 0, "run ID (default: the latest run)")
	if len(args) == 0 {
		return errors.New("usage: acron logs <name> [-run <id>]")
	}
	name := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	p := &genjobs.LogPayload{Name: name, Tail: 1 << 20}
	if *run != 0 {
		p.Run = run
	}
	l, err := c.Log(context.Background(), p)
	if err != nil {
		return explain(err)
	}
	fmt.Fprintf(stderr, "# %s run #%d %s %s\n", l.Job, l.Run.ID, l.Run.Status, shortTime(l.Run.StartedAt))
	if l.Run.OutputTruncated != nil && *l.Run.OutputTruncated {
		fmt.Fprintln(stderr, "# the output was larger than log.max_size: the log keeps its beginning and its end")
	}
	if l.Run.OutputPruned != nil && *l.Run.OutputPruned {
		fmt.Fprintln(stderr, "# the output is not kept: the run is older than the history of the job (history), and kept for history_days without it")
	}
	fmt.Fprint(stdout, l.Output)
	return nil
}

func cmdAction(action string) func(*config.Config, []string) error {
	return func(cfg *config.Config, args []string) error {
		fs := flag.NewFlagSet(action, flag.ContinueOnError)
		force := fs.Bool("force", false, "run: start at once, even if the groups of the job have no free slots")
		dry := fs.Bool("dry-run", false, "run: tell what a run would do, without running it (only the check runs)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		name, err := oneName(fs.Args())
		if err != nil {
			return err
		}
		c, err := newClient(cfg)
		if err != nil {
			return err
		}
		ctx := context.Background()
		switch action {
		case "run":
			if *dry {
				return dryRun(ctx, c, name)
			}
			r, err := c.Run(ctx, &genjobs.RunPayload{Name: name, Force: *force})
			if err != nil {
				return explain(err)
			}
			if r.Status == "queued" {
				fmt.Fprintf(stdout, "queued run #%d of %s: it waits (`acron show %s` tells why; -force starts it at once)\n", r.ID, name, name)
				return nil
			}
			fmt.Fprintf(stdout, "started run #%d of %s; see `acron logs %s`\n", r.ID, name, name)
			return nil
		case "cancel":
			err = c.Cancel(ctx, &genjobs.CancelPayload{Name: name})
		case "rm":
			err = c.Delete(ctx, &genjobs.DeletePayload{Name: name})
		}
		if err != nil {
			return explain(err)
		}
		fmt.Fprintf(stdout, "%s: %s\n", action, name)
		return nil
	}
}

// cmdAck acknowledges the failure of a failing job, or takes it back.
func cmdAck(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("ack", flag.ContinueOnError)
	note := fs.String("m", "", "what was done about it, in a few words")
	undo := fs.Bool("undo", false, "take the acknowledgement back: the job is to see to again")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name, err := oneName(fs.Args())
	if err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if *undo {
		if _, err := c.Unacknowledge(ctx, &genjobs.UnacknowledgePayload{Name: name}); err != nil {
			return explain(err)
		}
		fmt.Fprintf(stdout, "%s: the acknowledgement is taken back\n", name)
		return nil
	}
	p := &genjobs.AcknowledgePayload{Name: name}
	if *note != "" {
		p.Note = note
	}
	j, err := c.Acknowledge(ctx, p)
	if err != nil {
		return explain(err)
	}
	fmt.Fprintf(stdout, "%s: acknowledged the failure of run #%d; a run that fails again is to see to again\n", name, j.Acknowledged.RunID)
	return nil
}

// notePart is ": note" for a note given, "" for none.
func notePart(note *string) string {
	if note == nil || *note == "" {
		return ""
	}
	return ": " + *note
}

// dryRun prints what a run of a job would do now.
func dryRun(ctx context.Context, c *genjobs.Client, name string) error {
	d, err := c.DryRun(ctx, &genjobs.DryRunPayload{Name: name})
	if err != nil {
		return explain(err)
	}
	if d.WaitReason != nil {
		fmt.Fprintf(stdout, "wait:    %s\n", *d.WaitReason)
	} else {
		fmt.Fprintln(stdout, "wait:    none, it would start at once")
	}
	if ck := d.Check; ck != nil {
		fmt.Fprintf(stdout, "check:   %s\n", ck.Command)
		if ck.Error != nil {
			fmt.Fprintf(stdout, "         failed: %s\n", *ck.Error)
		}
		if ck.Log != nil && strings.TrimSpace(*ck.Log) != "" {
			pad := strings.Repeat(" ", 11)
			fmt.Fprintf(stdout, "         stderr:\n%s%s\n", pad, strings.ReplaceAll(strings.TrimRight(*ck.Log, "\n"), "\n", "\n"+pad))
		}
		for _, it := range ck.Items {
			fmt.Fprintf(stdout, "         %-5s  %s\n", it.Status, it.Line)
		}
	}
	if !d.WouldRun {
		fmt.Fprintln(stdout, "run:     the job would not run")
		return nil
	}
	fmt.Fprintf(stdout, "run:     in %s, timeout %dm\n", d.Workdir, d.TimeoutMinutes)
	if d.Processes != nil && *d.Processes > 1 {
		fmt.Fprintf(stdout, "         a process for each of %d items; below, what the first gets\n", *d.Processes)
	}
	if d.Error != nil {
		fmt.Fprintf(stdout, "         %s\n", *d.Error)
	}
	if len(d.Args) > 0 {
		fmt.Fprintf(stdout, "args:    %q\n", d.Args)
	}
	for _, e := range d.Env {
		fmt.Fprintf(stdout, "env:     %s\n", e)
	}
	if d.Stdin != nil && *d.Stdin != "" {
		fmt.Fprintf(stdout, "stdin:\n%s\n", indent(*d.Stdin))
	}
	return nil
}

// cmdRerun runs a past run of a job again, with the input it had.
func cmdRerun(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("rerun", flag.ContinueOnError)
	force := fs.Bool("force", false, "start at once, even if the groups of the job have no free slots")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: acron rerun [-force] <name> <run-id>")
	}
	name := fs.Arg(0)
	id, err := strconv.ParseInt(strings.TrimPrefix(fs.Arg(1), "#"), 10, 64)
	if err != nil {
		return fmt.Errorf("run %q: give the ID of a run, as acron show lists them", fs.Arg(1))
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	r, err := c.Rerun(context.Background(), &genjobs.RerunPayload{Name: name, Run: id, Force: *force})
	if err != nil {
		return explain(err)
	}
	if r.Status == "queued" {
		fmt.Fprintf(stdout, "queued run #%d of %s, again with the input of #%d: it waits (`acron show %s` tells why; -force starts it at once)\n", r.ID, name, id, name)
		return nil
	}
	fmt.Fprintf(stdout, "started run #%d of %s, again with the input of #%d; see `acron logs %s`\n", r.ID, name, id, name)
	return nil
}

// cmdItems lists the items that runs of a job took, or forgets some.
func cmdItems(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("items", flag.ContinueOnError)
	status := fs.String("status", "", "only the items of this status: done, failed or dead")
	reset := fs.Bool("reset", false, "forget the items (those of -status or -keys, or all), so that the check finds them new")
	keys := fs.String("keys", "", "with -reset: the keys of the items, comma separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name, err := oneName(fs.Args())
	if err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	var st *string
	if *status != "" {
		st = status
	}
	if *reset {
		p := &genjobs.ResetItemsPayload{Name: name, Status: st}
		if *keys != "" {
			p.Keys = strings.Split(*keys, ",")
		}
		res, err := c.ResetItems(ctx, p)
		if err != nil {
			return explain(err)
		}
		fmt.Fprintf(stdout, "forgot %d items of %s\n", res.Reset, name)
		return nil
	}
	res, err := c.ListItems(ctx, &genjobs.ListItemsPayload{Name: name, Status: st})
	if err != nil {
		return explain(err)
	}
	if len(res.Items) == 0 {
		fmt.Fprintln(stdout, "no items")
		return nil
	}
	rows := [][]string{{"STATUS", "KEY", "FAILURES", "UPDATED", "RUN"}}
	for _, it := range res.Items {
		run := "-"
		if it.Run != nil {
			run = fmt.Sprintf("#%d", *it.Run)
		}
		rows = append(rows, []string{it.Status, it.Key, strconv.Itoa(it.Attempts), shortTime(it.UpdatedAt), run})
	}
	printTable(rows)
	return nil
}

func cmdGroups(cfg *config.Config, _ []string) error {
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	res, err := c.ListGroups(context.Background())
	if err != nil {
		return explain(err)
	}
	if len(res.Groups) == 0 && len(res.Undefined) == 0 {
		fmt.Fprintln(stdout, "no groups")
		return nil
	}
	rows := [][]string{{"GROUP", "SLOTS", "RULES", "NEXT START", "JOBS", "WAITING"}}
	for _, g := range res.Groups {
		waiting := "-"
		if len(g.Waiting) > 0 {
			waiting = strings.Join(g.Waiting, ", ")
		}
		rules := []string{g.Queue}
		if g.MinGap != nil {
			rules = append(rules, "min_gap "+*g.MinGap)
		}
		if g.Cooldown != nil {
			rules = append(rules, "cooldown "+*g.Cooldown)
		}
		if len(g.Blackout) > 0 {
			rules = append(rules, "blackout "+strings.Join(g.Blackout, " / "))
		}
		next := "-"
		if g.NextStartAt != nil {
			next = shortTime(*g.NextStartAt)
		}
		rows = append(rows, []string{g.Name, fmt.Sprintf("%d/%d", g.InUse, g.MaxConcurrent), strings.Join(rules, ", "), next,
			strings.Join(g.Jobs, ", "), waiting})
	}
	printTable(rows)
	if len(res.Undefined) > 0 {
		fmt.Fprintf(stderr, "\nnot defined (runs of their jobs wait until they are): %s\n", strings.Join(res.Undefined, ", "))
	}
	return nil
}

func cmdQueue(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("queue", flag.ContinueOnError)
	tag := fs.String("tag", "", "list only the runs of the jobs with all these tags, comma separated")
	group := fs.String("group", "", "list only the runs of the jobs in this group")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	p := &genjobs.ListQueuePayload{}
	if *tag != "" {
		p.Tag = strings.Split(*tag, ",")
	}
	if *group != "" {
		p.Group = group
	}
	q, err := c.ListQueue(context.Background(), p)
	if err != nil {
		return explain(err)
	}
	now := time.Now()
	if len(q.Blocked) > 0 {
		// They never start as they are: first, with what to change.
		fmt.Fprintln(stderr, "cannot start until the job or its group is changed:")
		rows := [][]string{{"JOB", "RUN", "WAITED", "REASON", "FIX"}}
		for _, r := range q.Blocked {
			rows = append(rows, []string{r.Job, fmt.Sprintf("#%d", r.RunID), since(r.QueuedAt, now), deref(r.Reason), blockedFix(r.Wait)})
		}
		printTable(rows)
		fmt.Fprintln(stdout)
	}
	if len(q.Queued) == 0 {
		fmt.Fprintln(stdout, "no runs wait")
	} else {
		rows := [][]string{{"#", "JOB", "RUN", "TRIGGER", "WAITED", "REASON", "DEADLINE"}}
		for _, r := range q.Queued {
			reason := "not looked at yet"
			if r.Reason != nil {
				reason = *r.Reason
			}
			if r.HoldsBack {
				reason += " (holds the later runs back)"
			}
			deadline := "-"
			if r.Deadline != nil {
				deadline = shortTime(*r.Deadline)
				if r.OnDeadline != nil {
					deadline += " " + *r.OnDeadline // skip or overdue
				}
			}
			rows = append(rows, []string{fmt.Sprint(r.Position), r.Job, fmt.Sprintf("#%d", r.RunID), r.Trigger,
				since(r.QueuedAt, now), reason, deadline})
		}
		printTable(rows)
	}
	if len(q.Running) > 0 {
		fmt.Fprintln(stdout)
		rows := [][]string{{"RUNNING", "RUN", "SINCE", "GROUPS", "WEIGHT", "TIMES OUT"}}
		for _, r := range q.Running {
			run, groups, timeout := "-", "-", "-"
			if r.RunID != nil {
				run = fmt.Sprintf("#%d", *r.RunID)
			}
			if len(r.Groups) > 0 {
				groups = strings.Join(r.Groups, ", ")
			}
			if r.TimeoutAt != nil {
				timeout = shortTime(*r.TimeoutAt)
			}
			rows = append(rows, []string{r.Job, run, shortTime(r.StartedAt) + " (" + since(r.StartedAt, now) + ")", groups, fmt.Sprint(r.Weight), timeout})
		}
		printTable(rows)
	}
	if len(q.Groups) > 0 {
		fmt.Fprintln(stdout)
		rows := [][]string{{"GROUP", "SLOTS", "QUEUE", "NEXT START"}}
		for _, g := range q.Groups {
			next := "-"
			if g.NextStartAt != nil {
				next = shortTime(*g.NextStartAt)
			}
			rows = append(rows, []string{g.Name, fmt.Sprintf("%d/%d", g.InUse, g.MaxConcurrent), g.Queue, next})
		}
		printTable(rows)
	}
	return nil
}

// blockedFix tells what to change so that a run that cannot start does.
func blockedFix(w *genjobs.QueueWait) string {
	if w == nil {
		return "-"
	}
	g := deref(w.Group)
	switch w.Kind {
	case "undefined":
		return fmt.Sprintf("define the group in ~/.acron/groups/%s.yaml, or fix the groups of the job", g)
	case "too_heavy":
		return fmt.Sprintf("lower the weight of the job, or raise max_concurrent of group %s", g)
	}
	return "-"
}

// secText is a number of seconds in a few characters, such as 45s, 2m30s or
// 1h5m.
func secText(n int) string {
	d := time.Duration(n) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", n)
	case d < time.Hour && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), n%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// runningNote tells how a run that started at s compares with the usual
// duration of the job: about how long it has left, or that it takes longer
// than usual.
func runningNote(s string, du *genjobs.UsualDuration, now time.Time) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || du == nil {
		return ""
	}
	took := int(now.Sub(t).Seconds())
	switch {
	case !du.Tentative && took > max(2*du.P90Seconds, du.P90Seconds+300): // as the daemon tells of a slow run
		return fmt.Sprintf(" (much longer than usual: 9 runs in 10 took at most %s; it may be stuck)", secText(du.P90Seconds))
	case took > du.P90Seconds && !du.Tentative: // a tentative p90 is about the longest run
		return fmt.Sprintf(" (longer than usual: 9 runs in 10 took at most %s)", secText(du.P90Seconds))
	case took < du.MedianSeconds:
		return fmt.Sprintf(" (usually %s: about %s left)", secText(du.MedianSeconds), secText(du.MedianSeconds-took))
	}
	return fmt.Sprintf(" (usually %s)", secText(du.MedianSeconds))
}

// since tells how long ago the time s was, such as 12m or 1h5m.
func since(s string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "-"
	}
	d := now.Sub(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
}

func cmdUI(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	logout := fs.Bool("logout", false, "end the logins of the dashboard in every browser")
	compact := fs.Bool("compact", false, "open the summary page, one narrow column, in a window of its own (of Chrome or Edge, when there is one)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *logout {
		return logoutAll(cfg)
	}
	u, err := loginURL(cfg)
	if err != nil {
		return err
	}
	if *compact {
		// The login redirects to the dashboard, and the browser keeps the fragment.
		u += "#compact"
		if cmd := appWindow(u); cmd != nil {
			if err := cmd.Start(); err == nil {
				fmt.Fprintln(stdout, "opened the summary page:", cfg.BaseURL()+"/#compact")
				return nil
			}
		}
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(stdout, "open this URL in a browser within a minute:", u)
		return nil
	}
	fmt.Fprintln(stdout, "opened the dashboard:", cfg.BaseURL())
	return nil
}

// logoutAll ends the sessions of the dashboard in every browser.
func logoutAll(cfg *config.Config) error {
	c, err := newLocalClient(cfg, 30*time.Second)
	if err != nil {
		return err
	}
	res, err := c.EndSessions(context.Background())
	if err != nil {
		return fmt.Errorf("end the logins: %w", explain(err))
	}
	fmt.Fprintf(stdout, "ended %d logins of the dashboard; run `acron ui` to log in again\n", res.Deleted)
	return nil
}

// loginURL is the URL that logs the browser in to the dashboard: it carries
// a code that the daemon gives over the socket, good for one use within a
// minute.
func loginURL(cfg *config.Config) (string, error) {
	c, err := newLocalClient(cfg, 30*time.Second)
	if err != nil {
		return "", err
	}
	res, err := c.LoginCode(context.Background())
	if err != nil {
		return "", fmt.Errorf("get a login code: %w", explain(err))
	}
	base := cfg.BaseURL()
	if strings.HasPrefix(res.URL, "http://") {
		base = res.URL
	}
	return base + "/login?code=" + url.QueryEscape(res.Code), nil
}

// newLocalClient returns a client of the local service of the daemon (API
// keys, authorizations of OAuth, logins of the dashboard, stopping), which
// only the socket serves. timeout 0 is no limit.
func newLocalClient(cfg *config.Config, timeout time.Duration) (*genlocal.Client, error) {
	doer, host, err := daemonHTTP(cfg, timeout)
	if err != nil {
		return nil, err
	}
	c := genlocalclient.NewClient("http", host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	return genlocal.NewClient(c.LoginCode(), c.EndSessions(), c.ListKeys(), c.CreateKey(), c.DeleteKey(), c.ListOauth(), c.RevokeOauth(), c.PrepareStop(), c.Shutdown()), nil
}

func oneName(args []string) (string, error) {
	if len(args) != 1 {
		return "", errors.New("give one job name")
	}
	return args[0], nil
}

func shortTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	t = t.Local()
	if y, m, d := time.Now().Date(); t.Year() == y && t.Month() == m && t.Day() == d {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// cmdPauseResume pauses or resumes one job by name, or the jobs that match
// the filters (as ls takes them) and the names given, after a confirmation.
func cmdPauseResume(action string) func(*config.Config, []string) error {
	return func(cfg *config.Config, args []string) error {
		fs := flag.NewFlagSet(action, flag.ContinueOnError)
		tag := fs.String("tag", "", "the jobs with all these tags, comma separated")
		group := fs.String("group", "", "the jobs in this group")
		state := fs.String("state", "", "the jobs in these states, comma separated (failing,blocked,overdue,running,queued,ok,idle,paused,done)")
		all := fs.Bool("all", false, "all jobs")
		yes := fs.Bool("y", false, "do not ask for a confirmation")
		var stop *bool
		if action == "pause" {
			stop = fs.Bool("stop", false, "also stop the running runs of interruptible jobs")
		}
		if err := fs.Parse(args); err != nil {
			return err
		}
		sel := &genjobs.JobSelector{Names: fs.Args(), All: *all}
		if *tag != "" {
			sel.Tag = strings.Split(*tag, ",")
		}
		if *group != "" {
			sel.Group = group
		}
		if *state != "" {
			sel.State = strings.Split(*state, ",")
		}
		filtered := len(sel.Tag) > 0 || sel.Group != nil || len(sel.State) > 0 || *all
		if !filtered && len(sel.Names) == 0 {
			return errors.New("give job names, or the jobs to act on with -tag, -group, -state or -all")
		}
		c, err := newClient(cfg)
		if err != nil {
			return err
		}
		ctx := context.Background()
		stopRunning := stop != nil && *stop

		// One job by name: as before, with no confirmation.
		if !filtered && len(sel.Names) == 1 {
			name := sel.Names[0]
			var j *genjobs.Job
			if action == "pause" {
				j, err = c.Pause(ctx, &genjobs.PausePayload{Name: name, StopRunning: stopRunning})
			} else {
				j, err = c.Resume(ctx, &genjobs.ResumePayload{Name: name})
			}
			if err != nil {
				return explain(err)
			}
			fmt.Fprintf(stdout, "%s: %s\n", action, name)
			if action == "pause" && j.State == "running" {
				if stopRunning && j.Interruptible != nil && *j.Interruptible {
					fmt.Fprintln(stdout, "its running run is being stopped")
				} else {
					fmt.Fprintln(stdout, "its running run goes on")
				}
			}
			return nil
		}

		if !*yes {
			lp := &genjobs.ListPayload{Sort: "name", Tag: sel.Tag, Group: sel.Group, State: sel.State}
			jobs, _, err := listAll(c, lp)
			if err != nil {
				return explain(err)
			}
			var names []string
			for _, j := range jobs {
				if len(sel.Names) == 0 || slices.Contains(sel.Names, j.Name) {
					names = append(names, j.Name)
				}
			}
			if len(names) == 0 {
				fmt.Fprintln(stdout, "no jobs match")
				return nil
			}
			fmt.Fprintf(stdout, "%s %d job(s): %s\n", action, len(names), strings.Join(names, ", "))
			if !confirm("go on? [y/N] ") {
				return errors.New("canceled")
			}
		}
		var res *genjobs.BulkResult
		if action == "pause" {
			res, err = c.PauseJobs(ctx, &genjobs.PauseJobsPayload{Names: sel.Names, Tag: sel.Tag, Group: sel.Group,
				State: sel.State, All: sel.All, StopRunning: stopRunning})
		} else {
			res, err = c.ResumeJobs(ctx, sel)
		}
		if err != nil {
			return explain(err)
		}
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "JOB\tRESULT\tRUN\tERROR")
		failed := 0
		for _, it := range res.Jobs {
			run, msg := "", ""
			if it.Run != nil {
				run = *it.Run
			}
			if it.Error != nil {
				msg = *it.Error
				failed++
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", it.Name, it.Result, run, msg)
		}
		w.Flush()
		if failed > 0 {
			return fmt.Errorf("%d of %d job(s) failed", failed, len(res.Jobs))
		}
		return nil
	}
}

// confirm asks a yes or no question on the terminal.
func confirm(q string) bool {
	fmt.Fprint(stdout, q)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	v := strings.ToLower(strings.TrimSpace(line))
	return v == "y" || v == "yes"
}

// recentMarks shows the latest runs of a job, oldest first, one mark each:
// o succeeded, x failed (or timed out, or aborted), - stopped, > running.
func recentMarks(runs []*genjobs.Run) string {
	if len(runs) == 0 {
		return "-"
	}
	var b strings.Builder
	for _, r := range runs {
		switch r.Status {
		case "success":
			b.WriteByte('o')
		case "failed", "timeout", "aborted", "denied":
			b.WriteByte('x')
		case "stopped":
			b.WriteByte('-')
		case "running", "pending":
			b.WriteByte('>')
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// sandboxLines tells the bounds of the sandbox of a job, a line each, for
// acron show.
func sandboxLines(sb *genjobs.Sandbox) []string {
	besides := func(list []string) string {
		if len(list) == 0 {
			return ""
		}
		return " and " + strings.Join(list, ", ")
	}
	hosts := "no host"
	if len(sb.Network) > 0 {
		hosts = strings.Join(sb.Network, ", ")
	}
	lines := []string{
		// A place written is read too.
		"sandbox\treads the home directory only in the workdir" + besides(append(slices.Clone(sb.Read), sb.Write...)),
		"\twrites only in the workdir" + besides(sb.Write),
		"\tconnects to " + hosts,
	}
	if sb.AllowBash != nil && *sb.AllowBash {
		lines = append(lines, "\truns any command of Bash without asking (allow_bash)")
	}
	return lines
}
