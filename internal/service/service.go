// Package service implements the jobs service of the Goa design, which serves
// both the HTTP API and the MCP tools.
package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// Service implements genjobs.Service.
type Service struct {
	store       *store.Store
	catalog     *catalog.Catalog
	sched       *scheduler.Scheduler
	logDir      string
	home        string
	version     string
	lang        string
	timezone    string
	history     int
	historyDays int
	warnings    func() []*genjobs.DaemonWarning
	startedAt   time.Time
	now         func() time.Time
}

var _ genjobs.Service = (*Service)(nil)

// Options configures a Service.
type Options struct {
	Home    string // data directory, reported by status
	LogDir  string // directory of run logs
	Version string // version of the daemon
	Lang    string // language of the schedule texts: schedule.Ja or schedule.En
	// History is how many runs each job keeps unless it says otherwise; 0
	// for store.DefaultHistory.
	History int
	// HistoryDays is for how many days each job keeps its runs older than
	// its history, without their output, unless it says otherwise; 0 for
	// none.
	HistoryDays int
	// Timezone is the IANA name of the time zone of acron, reported by status;
	// empty for the local time of the system, not known by name.
	Timezone string
	// Warnings tells status of the things about the daemon to see to; nil
	// for none.
	Warnings func() []*genjobs.DaemonWarning
}

// New creates the service.
func New(st *store.Store, cat *catalog.Catalog, sched *scheduler.Scheduler, o Options) *Service {
	return &Service{
		store:       st,
		catalog:     cat,
		sched:       sched,
		logDir:      o.LogDir,
		home:        o.Home,
		version:     o.Version,
		lang:        o.Lang,
		timezone:    o.Timezone,
		history:     cmp.Or(o.History, store.DefaultHistory),
		historyDays: o.HistoryDays,
		warnings:    o.Warnings,
		startedAt:   time.Now(),
		now:         func() time.Time { return time.Now().Round(0) },
	}
}

// Get gets a job with its latest runs.
func (s *Service) Get(ctx context.Context, p *genjobs.GetPayload) (*genjobs.JobDetail, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	runs, err := s.store.ListRuns(ctx, j.ID, p.Runs)
	if err != nil {
		return nil, err
	}
	job, err := s.withLastRun(ctx, j)
	if err != nil {
		return nil, err
	}
	est, ok, err := s.estimateOf(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	res := &genjobs.JobDetail{Job: job, Runs: make([]*genjobs.Run, 0, len(runs))}
	for _, r := range runs {
		run := s.toRun(r)
		run.DurationNote = durationNote(r, est, ok)
		res.Runs = append(res.Runs, run)
	}
	if ok {
		res.Duration = toDuration(est)
	}
	if err := s.addCapacityWarnings(ctx, j, res.Job); err != nil {
		return nil, err
	}
	return res, nil
}

// Create creates a job.
func (s *Service) Create(ctx context.Context, p *genjobs.JobSpec) (*genjobs.Job, error) {
	j := &store.Job{
		Name:            p.Name,
		Description:     deref(p.Description),
		Schedule:        fromSchedule(p.Schedule),
		Kind:            p.Kind,
		Prompt:          deref(p.Prompt),
		Command:         deref(p.Command),
		Workdir:         p.Workdir,
		AllowedTools:    p.AllowedTools,
		DisallowedTools: p.DisallowedTools,
		Tools:           p.Tools,
		PermissionMode:  deref(p.PermissionMode),
		Model:           deref(p.Model),
		TimeoutSec:      p.TimeoutMinutes * 60,
		CatchUp:         p.CatchUp,
		Groups:          p.Groups,
		Tags:            p.Tags,
		Weight:          p.Weight,
		Interruptible:   p.Interruptible != nil && *p.Interruptible,
		History:         derefInt(p.History),
		HistoryDays:     derefInt(p.HistoryDays),
		Quiet:           p.Notify != nil && !*p.Notify,
		NotifyCommand:   deref(p.NotifyCommand),
		NotifyOn:        p.NotifyOn,
		Blackout:        p.Blackout,
		Sandbox:         fromSandbox(p.Sandbox),
		OnDenied:        onDenied(deref(p.OnDenied)),
		Enabled:         !p.Paused,
	}
	var err error
	if j.Retry, err = fromRetry(p.Retry); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if j.Check, err = fromCheck(p.Check); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if j.MaxWait, err = catalog.ParseDuration("max_wait", deref(p.MaxWait)); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if j.StopGrace, err = catalog.ParseDuration("stop_grace", deref(p.StopGrace)); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if j.Spread, err = catalog.ParseDuration("spread", deref(p.Spread)); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := catalog.Validate(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.checkBlackouts(ctx, j); err != nil {
		return nil, err
	}
	if err := s.checkOnce(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.schedule(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.catalog.Create(ctx, j); errors.Is(err, catalog.ErrExists) {
		return nil, genjobs.MakeConflict(fmt.Errorf("a job named %q exists, or a file %s", p.Name, s.catalog.Path(p.Name)))
	} else if err != nil {
		return nil, err
	}
	s.sched.Wake()
	res := s.toJob(j, nil, nil, nil, nil, nil)
	if err := s.addCapacityWarnings(ctx, j, res); err != nil {
		return nil, err
	}
	return res, nil
}

// Update changes some fields of a job.
func (s *Service) Update(ctx context.Context, p *genjobs.UpdatePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	var scheduleChanged bool
	if p.Schedule != nil {
		sp, err := schedule.Normalize(fromSchedule(p.Schedule))
		if err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
		// The same schedule keeps the way the file writes it.
		if scheduleChanged = !sp.Equal(j.Schedule); scheduleChanged {
			j.Schedule, j.ScheduleSource = sp, ""
		}
	}
	set(&j.Description, p.Description)
	set(&j.Prompt, p.Prompt)
	set(&j.Command, p.Command)
	set(&j.Workdir, p.Workdir)
	set(&j.PermissionMode, p.PermissionMode)
	set(&j.Model, p.Model)
	set(&j.CatchUp, p.CatchUp)
	set(&j.NotifyCommand, p.NotifyCommand)
	if p.DisallowedTools != nil {
		j.DisallowedTools = p.DisallowedTools
	}
	if p.Tools != nil {
		j.Tools = p.Tools // [] for none
	}
	if p.DefaultTools != nil && *p.DefaultTools {
		j.Tools = nil
	}
	if p.AllowedTools != nil {
		j.AllowedTools = p.AllowedTools
	}
	if p.TimeoutMinutes != nil {
		j.TimeoutSec = *p.TimeoutMinutes * 60
	}
	if p.Groups != nil {
		j.Groups = p.Groups
	}
	if p.Weight != nil {
		j.Weight = *p.Weight
	}
	if p.Tags != nil {
		j.Tags = p.Tags
	}
	if p.MaxWait != nil {
		if j.MaxWait, err = catalog.ParseDuration("max_wait", *p.MaxWait); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if p.Interruptible != nil {
		j.Interruptible = *p.Interruptible
	}
	if p.History != nil {
		j.History = *p.History
	}
	if p.HistoryDays != nil {
		j.HistoryDays = *p.HistoryDays
	}
	if p.Notify != nil {
		j.Quiet = !*p.Notify
	}
	if p.NotifyOn != nil {
		j.NotifyOn = p.NotifyOn
	}
	if p.Retry != nil {
		if j.Retry, err = fromRetry(p.Retry); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if p.NoRetry != nil && *p.NoRetry {
		j.Retry = nil
	}
	if p.Blackout != nil {
		j.Blackout = p.Blackout
	}
	if p.Check != nil {
		if j.Check, err = fromCheck(p.Check); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if p.NoCheck != nil && *p.NoCheck {
		j.Check = nil
	}
	if p.OnDenied != nil {
		j.OnDenied = onDenied(*p.OnDenied)
	}
	if p.Sandbox != nil {
		j.Sandbox = fromSandbox(p.Sandbox)
	}
	if p.NoSandbox != nil && *p.NoSandbox {
		j.Sandbox = nil
	}
	if p.StopGrace != nil {
		if j.StopGrace, err = catalog.ParseDuration("stop_grace", *p.StopGrace); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if p.Spread != nil {
		spread, err := catalog.ParseDuration("spread", *p.Spread)
		if err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
		// The times move with it, as with a new schedule.
		scheduleChanged = scheduleChanged || spread != j.Spread
		j.Spread = spread
	}
	if err := catalog.Validate(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.checkBlackouts(ctx, j); err != nil {
		return nil, err
	}
	if scheduleChanged {
		if err := s.checkOnce(j); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
		if err := s.schedule(j); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if err := s.catalog.Update(ctx, j, deref(p.Version)); errors.Is(err, catalog.ErrChanged) {
		return nil, genjobs.MakeConflict(fmt.Errorf("the file %s changed on disk; get the job and try again", s.catalog.Path(j.Name)))
	} else if errors.Is(err, catalog.ErrStale) {
		return nil, genjobs.MakeConflict(fmt.Errorf("job %q changed since it was read; get it and try again", j.Name))
	} else if err != nil {
		return nil, err
	}
	if scheduleChanged {
		if err := s.store.SetJobState(ctx, j.ID, j.Enabled, j.NextRunAt); err != nil {
			return nil, err
		}
	}
	s.sched.Wake()
	res, err := s.withLastRun(ctx, j)
	if err != nil {
		return nil, err
	}
	if err := s.addCapacityWarnings(ctx, j, res); err != nil {
		return nil, err
	}
	return res, nil
}

// addCapacityWarnings adds to the warnings of a job those of its groups whose
// slots its jobs cannot keep up with (see capacityWarnings). They are told
// by get_job, create_job and update_job, not list_jobs, as they read the
// runs of all the jobs of the groups.
func (s *Service) addCapacityWarnings(ctx context.Context, j *store.Job, res *genjobs.Job) error {
	w, err := s.capacityWarnings(ctx, j)
	if err != nil {
		return err
	}
	res.Warnings = append(res.Warnings, w...)
	return nil
}

// PreviewSchedule checks a schedule without saving it.
func (s *Service) PreviewSchedule(_ context.Context, p *genjobs.Schedule) (*genjobs.SchedulePreview, error) {
	sp, err := schedule.Normalize(fromSchedule(p))
	if err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	next, err := schedule.NextN(sp, s.now(), 3)
	if err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	res := &genjobs.SchedulePreview{Schedule: toSchedule(sp), ScheduleText: schedule.Text(sp, s.lang), NextRuns: []string{}}
	for _, t := range next {
		res.NextRuns = append(res.NextRuns, formatTime(t))
	}
	return res, nil
}

// Delete deletes a job with its runs and logs.
func (s *Service) Delete(ctx context.Context, p *genjobs.DeletePayload) error {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return err
	}
	s.sched.Cancel(ctx, j.ID)
	if err := s.catalog.Delete(ctx, j); err != nil {
		return err
	}
	s.sched.Wake()
	return os.RemoveAll(filepath.Join(s.logDir, strconv.FormatInt(j.ID, 10)))
}

// Pause stops running a job on schedule.
func (s *Service) Pause(ctx context.Context, p *genjobs.PausePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.pause(ctx, j, p.StopRunning); err != nil {
		return nil, err
	}
	return s.withLastRun(ctx, j)
}

// What a pause did to the run of a job that was running.
const (
	runStopped = "stopped" // stop_running, and the job is interruptible
	runGoesOn  = "running"
)

// pause pauses a job, dropping its scheduled run that waits in the queue, and
// with stop, stops its running run if the job is interruptible. It tells
// whether the job was enabled, and what became of a running run (empty for
// none).
func (s *Service) pause(ctx context.Context, j *store.Job, stop bool) (changed bool, run string, err error) {
	if j.Enabled {
		j.Enabled = false
		j.NextRunAt = nil
		if err := s.store.SetJobState(ctx, j.ID, j.Enabled, j.NextRunAt); err != nil {
			return false, "", err
		}
		// A scheduled run that waits in the queue is dropped.
		s.sched.Paused(ctx, j.ID)
		changed = true
	}
	if s.sched.IsRunning(j.ID) {
		run = runGoesOn
		if stop && j.Interruptible && s.sched.Stop(j.ID, scheduler.ErrStoppedByPause) {
			run = runStopped
		}
	}
	return changed, run, nil
}

// Resume runs a paused job on schedule again.
func (s *Service) Resume(ctx context.Context, p *genjobs.ResumePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if _, err := s.resume(ctx, j); err != nil {
		return nil, err
	}
	return s.withLastRun(ctx, j)
}

// resume runs a paused job on schedule again, and tells whether it was
// paused. A once schedule whose time has passed is a bad request.
func (s *Service) resume(ctx context.Context, j *store.Job) (bool, error) {
	if j.Enabled {
		return false, nil
	}
	j.Enabled = true
	if err := s.schedule(j); err != nil {
		j.Enabled = false
		return false, genjobs.MakeBadRequest(err)
	}
	if err := s.store.SetJobState(ctx, j.ID, j.Enabled, j.NextRunAt); err != nil {
		return false, err
	}
	s.sched.Wake()
	return true, nil
}

// Run starts a job now.
func (s *Service) Run(ctx context.Context, p *genjobs.RunPayload) (*genjobs.Run, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	r, err := s.sched.RunNow(ctx, j, p.Force)
	if errors.Is(err, scheduler.ErrAlreadyRunning) {
		return nil, genjobs.MakeConflict(fmt.Errorf("job %q is running", j.Name))
	}
	if errors.Is(err, scheduler.ErrAlreadyQueued) {
		return nil, genjobs.MakeConflict(fmt.Errorf("a run of job %q is queued; cancel it, or wait for it", j.Name))
	}
	if err != nil {
		return nil, err
	}
	return s.toRun(r), nil
}

// Rerun runs a past run of a job again, with its input.
func (s *Service) Rerun(ctx context.Context, p *genjobs.RerunPayload) (*genjobs.Run, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	past, err := s.store.GetRun(ctx, p.Run)
	if errors.Is(err, store.ErrNotFound) || (err == nil && past.JobID != j.ID) {
		return nil, genjobs.MakeNotFound(fmt.Errorf("job %q has no run %d", j.Name, p.Run))
	}
	if err != nil {
		return nil, err
	}
	r, err := s.sched.RerunNow(ctx, j, past, p.Force)
	switch {
	case errors.Is(err, scheduler.ErrNoInput):
		return nil, genjobs.MakeBadRequest(fmt.Errorf("run %d: %w; run the job as it is now with run_job", past.ID, err))
	case errors.Is(err, scheduler.ErrAlreadyRunning):
		return nil, genjobs.MakeConflict(fmt.Errorf("job %q is running", j.Name))
	case errors.Is(err, scheduler.ErrAlreadyQueued):
		return nil, genjobs.MakeConflict(fmt.Errorf("a run of job %q is queued; cancel it, or wait for it", j.Name))
	case err != nil:
		return nil, err
	}
	return s.toRun(r), nil
}

// Cancel stops the running run of a job.
func (s *Service) Cancel(ctx context.Context, p *genjobs.CancelPayload) error {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return err
	}
	if !s.sched.Cancel(ctx, j.ID) {
		return genjobs.MakeConflict(fmt.Errorf("job %q is not running and has no queued run", j.Name))
	}
	return nil
}

// Log gets the output of a run of a job.
func (s *Service) Log(ctx context.Context, p *genjobs.LogPayload) (*genjobs.RunLog, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	var r *store.Run
	if p.Run != nil {
		r, err = s.store.GetRun(ctx, *p.Run)
		if errors.Is(err, store.ErrNotFound) || (err == nil && r.JobID != j.ID) {
			return nil, genjobs.MakeNotFound(fmt.Errorf("job %q has no run %d", j.Name, *p.Run))
		}
		if err != nil {
			return nil, err
		}
	} else {
		runs, err := s.store.ListRuns(ctx, j.ID, 1)
		if err != nil {
			return nil, err
		}
		if len(runs) == 0 {
			return nil, genjobs.MakeNotFound(fmt.Errorf("job %q never ran", j.Name))
		}
		r = runs[0]
	}
	out, truncated, err := tail(r.LogPath, int64(p.Tail))
	if err != nil {
		return nil, err
	}
	return &genjobs.RunLog{Job: j.Name, Run: s.toRun(r), Output: out, Truncated: truncated, Input: toInput(r.Input)}, nil
}

// Status tells the version of the daemon and counts the jobs by state.
func (s *Service) Status(ctx context.Context) (*genjobs.Status, error) {
	jobs, err := s.allJobs(ctx)
	if err != nil {
		return nil, err
	}
	c := countStates(jobs)
	var warnings []*genjobs.DaemonWarning
	if s.warnings != nil {
		warnings = s.warnings()
	}
	if s.stalled(time.Now()) {
		warnings = append(warnings, &genjobs.DaemonWarning{Kind: "scheduler_stalled", Message: s.stalledText()})
	}
	q, err := s.ListQueue(ctx, nil)
	if err != nil {
		return nil, err
	}
	blocked := make([]*genjobs.BlockedRun, 0, len(q.Blocked))
	for _, r := range q.Blocked {
		blocked = append(blocked, &genjobs.BlockedRun{Job: r.Job, RunID: r.RunID, QueuedAt: r.QueuedAt, Wait: r.Wait, Reason: deref(r.Reason)})
	}
	var checked *string
	if t := s.sched.CheckedAt(); !t.IsZero() {
		v := formatTime(t)
		checked = &v
	}
	return &genjobs.Status{
		SchedulerCheckedAt: checked,
		QueuedRuns:         len(q.Queued) + len(q.Blocked),
		Blocked:            blocked,
		Warnings:           warnings,
		Version:            s.version,
		StartedAt:          formatTime(s.startedAt),
		Home:               s.home,
		Timezone:           s.timezone,
		Lang:               s.statusLang(),
		History:            s.history,
		HistoryDays:        s.historyDays,
		Jobs:               len(jobs),
		Running:            c.Running,
		Failing:            c.Failing,
		Acknowledged:       c.Acknowledged,
		Paused:             c.Paused,
	}, nil
}

// job finds a job by name, or returns not_found.
func (s *Service) job(ctx context.Context, name string) (*store.Job, error) {
	j, err := s.store.GetJobByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, genjobs.MakeNotFound(fmt.Errorf("no job named %q", name))
	}
	return j, err
}

// schedule sets the next run of an enabled job from now, and clears it for a paused one.
func (s *Service) schedule(j *store.Job) error {
	if !j.Enabled || j.Schedule.IsWithin() { // the scheduler plans a within job from its runs
		j.NextRunAt = nil
		return nil
	}
	next, err := j.Next(s.now())
	if err != nil {
		return err
	}
	if next == nil {
		return fmt.Errorf("the time of the once schedule, %s, has passed; set a new time with update_job, then resume the job", j.Schedule.At[0])
	}
	j.NextRunAt = next
	return nil
}

// checkBlackouts rejects a job whose blackout, with those of its groups,
// leaves it no time to run.
func (s *Service) checkBlackouts(ctx context.Context, j *store.Job) error {
	groups, err := s.store.ListGroups(ctx)
	if err != nil {
		return err
	}
	if err := catalog.CheckBlackouts(j, store.GroupMap(groups), s.now()); err != nil {
		return genjobs.MakeBadRequest(err)
	}
	return nil
}

// checkOnce rejects a once schedule whose time has passed, even for a paused job.
func (s *Service) checkOnce(j *store.Job) error {
	if !j.Schedule.IsOnce() {
		return nil
	}
	if next, err := j.Next(s.now()); err != nil {
		return err
	} else if next == nil {
		return fmt.Errorf("the time of the once schedule, %s, has passed", j.Schedule.At[0])
	}
	return nil
}

func (s *Service) withLastRun(ctx context.Context, j *store.Job) (*genjobs.Job, error) {
	last, settled, err := s.lastRunsOf(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	sum, err := s.store.JobRunSummary(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	ferrs, err := s.fileErrors(ctx)
	if err != nil {
		return nil, err
	}
	usages, err := s.store.Usages(ctx, s.now())
	if err != nil {
		return nil, err
	}
	res := s.toJob(j, last, settled, sum, ferrs, nil)
	res.Usage = toUsage(usages[j.ID])
	est, ok, err := s.estimateOf(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	if ok {
		res.Duration = toDuration(est)
	}
	return res, nil
}

// lastRunsOf returns the latest run of a job and its latest run not aborted
// (see stateRun).
func (s *Service) lastRunsOf(ctx context.Context, jobID int64) (last, settled *store.Run, err error) {
	if last, err = s.store.LastRun(ctx, jobID); err != nil {
		return nil, nil, err
	}
	if last == nil || last.Status != store.StatusAborted {
		return last, last, nil
	}
	settled, err = s.store.LastSettledRun(ctx, jobID)
	return last, settled, err
}

// fileErrors returns the errors of the job files, by job name.
func (s *Service) fileErrors(ctx context.Context) (map[string]store.FileError, error) {
	errs, err := s.store.FileErrors(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]store.FileError, len(errs))
	for _, e := range errs {
		m[e.Name] = e
	}
	return m, nil
}

// tail reads at most n bytes from the end of a file.
func tail(path string, n int64) (string, bool, error) {
	if path == "" {
		return "", false, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	truncated := fi.Size() > n
	if truncated {
		if _, err := f.Seek(-n, io.SeekEnd); err != nil {
			return "", false, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, n))
	if err != nil {
		return "", false, err
	}
	return string(b), truncated, nil
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func set(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

// StallAfter is how long the scheduler may go without looking at the jobs
// before it is told as stuck: it looks at least every 30 seconds while the
// machine is awake.
const StallAfter = 2 * time.Minute

// stalled tells whether the scheduler has not looked at the jobs for
// StallAfter at now; before it first did, counted from the start. Both
// times keep their monotonic readings, so the sleep of the machine, in which
// the scheduler does not look, is not counted.
func (s *Service) stalled(now time.Time) bool {
	t := s.sched.CheckedAt()
	if t.IsZero() {
		t = s.startedAt
	}
	return now.Sub(t) >= StallAfter
}

// stalledText tells that the scheduler is stuck, and what to do.
func (s *Service) stalledText() string {
	since := "it started"
	if t := s.sched.CheckedAt(); !t.IsZero() {
		since = formatTime(t)
	}
	if s.lang == "ja" {
		if since == "it started" {
			return "スケジューラが起動してから一度も判定していません。ジョブは起動しません。acron restart で再起動してください"
		}
		return "スケジューラが " + since + " から判定していません。ジョブは起動しません。acron restart で再起動してください"
	}
	return "the scheduler has not looked at the jobs since " + since + ", so no job starts: run acron restart"
}

// Health tells whether the daemon works: nil, or an error whose text is
// database_unavailable (the database does not answer) or scheduler_stalled.
// It tells nothing more, as anyone on the machine may ask (GET /healthz).
func (s *Service) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		return errors.New("database_unavailable")
	}
	if s.stalled(time.Now()) {
		return errors.New("scheduler_stalled")
	}
	return nil
}

// ListRuns lists a page of the runs of a job, newest first.
func (s *Service) ListRuns(ctx context.Context, p *genjobs.ListRunsPayload) (*genjobs.RunList, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	var before int64
	if p.Before != nil {
		before = *p.Before
	}
	// One more than asked tells whether there is a next page.
	runs, total, err := s.store.PageRuns(ctx, j.ID, p.Status, before, p.Limit+1)
	if err != nil {
		return nil, err
	}
	res := &genjobs.RunList{Runs: make([]*genjobs.Run, 0, len(runs)), Total: total}
	if len(runs) > p.Limit {
		runs = runs[:p.Limit]
		next := runs[len(runs)-1].ID
		res.NextBefore = &next
	}
	est, ok, err := s.estimateOf(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		run := s.toRun(r)
		run.DurationNote = durationNote(r, est, ok)
		res.Runs = append(res.Runs, run)
	}
	return res, nil
}

// statusLang is the language of the daemon as the status tells it: ja or
// en.
func (s *Service) statusLang() string {
	if s.lang == "ja" {
		return "ja"
	}
	return "en"
}

// onDenied writes the default (warn) as no value, so that the file of a job
// set back to it has no on_denied, as before it was set.
func onDenied(v string) string {
	if v == store.OnDeniedWarn {
		return ""
	}
	return v
}
