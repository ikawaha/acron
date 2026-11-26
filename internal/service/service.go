// Package service implements the jobs service of the Goa design, which serves
// both the HTTP API and the MCP tools.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/store"
)

// Service implements genjobs.Service.
type Service struct {
	store     *store.Store
	sched     *scheduler.Scheduler
	logDir    string
	home      string
	version   string
	startedAt time.Time
	now       func() time.Time
}

var _ genjobs.Service = (*Service)(nil)

// Options configures a Service.
type Options struct {
	Home    string // data directory, reported by status
	LogDir  string // directory of run logs
	Version string // version of the daemon
}

// New creates the service.
func New(st *store.Store, sched *scheduler.Scheduler, o Options) *Service {
	return &Service{
		store:     st,
		sched:     sched,
		logDir:    o.LogDir,
		home:      o.Home,
		version:   o.Version,
		startedAt: time.Now(),
		now:       func() time.Time { return time.Now().Round(0) },
	}
}

// List lists jobs with their state, next run and latest run.
func (s *Service) List(ctx context.Context) (*genjobs.JobList, error) {
	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	last, err := s.store.LastRuns(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.JobList{Jobs: make([]*genjobs.Job, 0, len(jobs))}
	for _, j := range jobs {
		res.Jobs = append(res.Jobs, s.toJob(j, last[j.ID]))
	}
	return res, nil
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
	var last *store.Run
	if len(runs) > 0 {
		last = runs[0]
	}
	res := &genjobs.JobDetail{Job: s.toJob(j, last), Runs: make([]*genjobs.Run, 0, len(runs))}
	for _, r := range runs {
		res.Runs = append(res.Runs, s.toRun(r))
	}
	return res, nil
}

// Create creates a job.
func (s *Service) Create(ctx context.Context, p *genjobs.JobSpec) (*genjobs.Job, error) {
	if _, err := s.store.GetJobByName(ctx, p.Name); err == nil {
		return nil, genjobs.MakeConflict(fmt.Errorf("a job named %q exists", p.Name))
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	j := &store.Job{
		Name:           p.Name,
		Description:    deref(p.Description),
		Schedule:       p.Schedule,
		Kind:           p.Kind,
		Prompt:         deref(p.Prompt),
		Command:        deref(p.Command),
		Workdir:        p.Workdir,
		AllowedTools:   p.AllowedTools,
		PermissionMode: deref(p.PermissionMode),
		Model:          deref(p.Model),
		TimeoutSec:     p.TimeoutMinutes * 60,
		CatchUp:        p.CatchUp,
		Enabled:        !p.Paused,
	}
	if err := validate(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.checkOnce(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.schedule(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if err := s.store.CreateJob(ctx, j); err != nil {
		return nil, err
	}
	s.sched.Wake()
	return s.toJob(j, nil), nil
}

// Update changes some fields of a job.
func (s *Service) Update(ctx context.Context, p *genjobs.UpdatePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	scheduleChanged := p.Schedule != nil && *p.Schedule != j.Schedule
	set(&j.Description, p.Description)
	set(&j.Schedule, p.Schedule)
	set(&j.Prompt, p.Prompt)
	set(&j.Command, p.Command)
	set(&j.Workdir, p.Workdir)
	set(&j.PermissionMode, p.PermissionMode)
	set(&j.Model, p.Model)
	set(&j.CatchUp, p.CatchUp)
	if p.AllowedTools != nil {
		j.AllowedTools = p.AllowedTools
	}
	if p.TimeoutMinutes != nil {
		j.TimeoutSec = *p.TimeoutMinutes * 60
	}
	if err := validate(j); err != nil {
		return nil, genjobs.MakeBadRequest(err)
	}
	if scheduleChanged {
		if err := s.checkOnce(j); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
		if err := s.schedule(j); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
	}
	if err := s.store.UpdateJob(ctx, j); err != nil {
		return nil, err
	}
	s.sched.Wake()
	return s.withLastRun(ctx, j)
}

// Delete deletes a job with its runs and logs.
func (s *Service) Delete(ctx context.Context, p *genjobs.DeletePayload) error {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return err
	}
	s.sched.Cancel(j.ID)
	if err := s.store.DeleteJob(ctx, j.ID); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.logDir, strconv.FormatInt(j.ID, 10)))
}

// Pause stops running a job on schedule.
func (s *Service) Pause(ctx context.Context, p *genjobs.PausePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if j.Enabled {
		j.Enabled = false
		j.NextRunAt = nil
		if err := s.store.UpdateJob(ctx, j); err != nil {
			return nil, err
		}
	}
	return s.withLastRun(ctx, j)
}

// Resume runs a paused job on schedule again.
func (s *Service) Resume(ctx context.Context, p *genjobs.ResumePayload) (*genjobs.Job, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if !j.Enabled {
		j.Enabled = true
		if err := s.schedule(j); err != nil {
			return nil, genjobs.MakeBadRequest(err)
		}
		if err := s.store.UpdateJob(ctx, j); err != nil {
			return nil, err
		}
		s.sched.Wake()
	}
	return s.withLastRun(ctx, j)
}

// Run starts a job now.
func (s *Service) Run(ctx context.Context, p *genjobs.RunPayload) (*genjobs.Run, error) {
	j, err := s.job(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	r, err := s.sched.RunNow(ctx, j)
	if errors.Is(err, scheduler.ErrAlreadyRunning) {
		return nil, genjobs.MakeConflict(fmt.Errorf("job %q is running", j.Name))
	}
	if err != nil {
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
	if !s.sched.Cancel(j.ID) {
		return genjobs.MakeConflict(fmt.Errorf("job %q is not running", j.Name))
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
	return &genjobs.RunLog{Job: j.Name, Run: s.toRun(r), Output: out, Truncated: truncated}, nil
}

// Status tells the version of the daemon and counts the jobs by state.
func (s *Service) Status(ctx context.Context) (*genjobs.Status, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	res := &genjobs.Status{
		Version:   s.version,
		StartedAt: formatTime(s.startedAt),
		Home:      s.home,
		Jobs:      len(list.Jobs),
	}
	for _, j := range list.Jobs {
		switch j.State {
		case stateRunning:
			res.Running++
		case stateFailing:
			res.Failing++
		case statePaused:
			res.Paused++
		}
	}
	return res, nil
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
	if !j.Enabled {
		j.NextRunAt = nil
		return nil
	}
	next, err := scheduler.NextAfter(j.Schedule, s.now())
	if err != nil {
		return err
	}
	if next == nil {
		return fmt.Errorf("the time of %q has passed; set a new time with update_job, then resume the job", j.Schedule)
	}
	j.NextRunAt = next
	return nil
}

// checkOnce rejects a once schedule whose time has passed, even for a paused job.
func (s *Service) checkOnce(j *store.Job) error {
	if !scheduler.IsOnce(j.Schedule) {
		return nil
	}
	if next, err := scheduler.NextAfter(j.Schedule, s.now()); err != nil {
		return err
	} else if next == nil {
		return fmt.Errorf("the time of %q has passed", j.Schedule)
	}
	return nil
}

func (s *Service) withLastRun(ctx context.Context, j *store.Job) (*genjobs.Job, error) {
	runs, err := s.store.ListRuns(ctx, j.ID, 1)
	if err != nil {
		return nil, err
	}
	var last *store.Run
	if len(runs) > 0 {
		last = runs[0]
	}
	return s.toJob(j, last), nil
}

// validate checks a job before it is saved, and puts its schedule in the canonical form.
func validate(j *store.Job) error {
	expr, err := scheduler.NormalizeSchedule(j.Schedule)
	if err != nil {
		return err
	}
	j.Schedule = expr
	if !filepath.IsAbs(j.Workdir) {
		return fmt.Errorf("workdir %q is not an absolute path", j.Workdir)
	}
	if fi, err := os.Stat(j.Workdir); err != nil || !fi.IsDir() {
		return fmt.Errorf("workdir %q is not a directory", j.Workdir)
	}
	switch j.Kind {
	case store.KindPrompt:
		if j.Prompt == "" {
			return errors.New("a job of kind prompt needs a prompt")
		}
	case store.KindCommand:
		if j.Command == "" {
			return errors.New("a job of kind command needs a command")
		}
	}
	return nil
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
