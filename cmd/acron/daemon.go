package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kardianos/service"

	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/notify"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/server"
	jobsvc "github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

// program runs the daemon under the service manager (launchd, systemd or
// Windows services) or in the foreground.
type program struct {
	cfg    *config.Config
	cancel context.CancelFunc
	done   chan error
}

// Start starts the daemon without blocking, as the service manager requires.
func (p *program) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	ready := make(chan error, 1)
	go func() { p.done <- runDaemon(ctx, p.cfg, ready) }()
	return <-ready
}

// Stop stops the daemon and waits for it.
func (p *program) Stop(service.Service) error {
	if p.cancel == nil {
		return nil
	}
	p.cancel()
	return <-p.done
}

// cmdDaemon runs the daemon. Under a service manager it reports to it; in a
// terminal it runs until interrupted.
func cmdDaemon(cfg *config.Config, _ []string) error {
	if !service.Interactive() {
		s, err := newService(cfg, &program{cfg: cfg})
		if err != nil {
			return err
		}
		return s.Run()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ready := make(chan error, 1)
	return runDaemon(ctx, cfg, ready)
}

// runDaemon runs the scheduler and the HTTP server until ctx is canceled.
// It sends nil to ready once it listens, or the error that kept it from starting.
func runDaemon(ctx context.Context, cfg *config.Config, ready chan<- error) (err error) {
	defer func() {
		if err != nil {
			select {
			case ready <- err:
			default:
			}
		}
	}()
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	tz, loc, err := cfg.EnsureTimezone()
	if err != nil {
		return fmt.Errorf("time zone: %w", err)
	}
	if loc != nil {
		time.Local = loc // before any goroutine reads it
	}
	logFile, err := os.OpenFile(filepath.Join(cfg.Home, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, logFile), nil))
	slog.SetDefault(logger)

	token, err := cfg.EnsureToken()
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	// Failures are told of as events, and as notifications of the OS. The
	// listener is set before the files are read, so that files that cannot
	// be used at start are told of too.
	nset, err := cfg.Notify()
	if err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	notifier := &notify.Notifier{Store: st, Log: logger, Repeat: nset.Repeat, Lang: config.Lang()}
	if nset.OS {
		notifier.Show = notify.ShowOS
	}
	notifier.Command, notifier.BaseURL = nset.Command, cfg.BaseURL()
	if notifier.Home, err = os.UserHomeDir(); err != nil {
		notifier.Home = cfg.Home
	}
	notifier.Start(ctx)
	st.OnEvent(notifier.Notify)

	// The job files are read before the scheduler starts, so that it sees
	// the jobs as the files define them.
	cat := catalog.New(cfg.JobsDir(), cfg.GroupsDir(), st, logger)
	if n, err := cat.ImportLegacy(ctx); err != nil {
		return fmt.Errorf("write the jobs of the database as files: %w", err)
	} else if n > 0 {
		logger.Info("wrote the jobs of the database as files", "count", n, "dir", cfg.JobsDir())
	}
	if err := cat.Sync(ctx); err != nil {
		return fmt.Errorf("read job files: %w", err)
	}
	if n, err := scheduler.ApplyTimezone(ctx, st, time.Local.String(), time.Now()); err != nil {
		return fmt.Errorf("time zone: %w", err)
	} else if n > 0 {
		logger.Info("the time zone changed; computed the next runs again", "timezone", time.Local.String(), "jobs", n)
	}

	history, err := cfg.History()
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	runner := &scheduler.Runner{LogDir: cfg.LogDir(), StateDir: filepath.Join(cfg.Home, "state"), ClaudeBin: os.Getenv("ACRON_CLAUDE"), Log: logger}
	sched := scheduler.New(st, runner, logger, scheduler.WithHistory(history),
		scheduler.WithFinished(func(j *store.Job, run *store.Run, before store.FailureState) {
			notifier.RunFinished(context.Background(), j, run, before)
		}))
	cat.OnChange(sched.Wake)
	svc := jobsvc.New(st, cat, sched, jobsvc.Options{Home: cfg.Home, LogDir: cfg.LogDir(), Version: version(),
		Lang: config.Lang(), Timezone: tz, History: history})

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s (is another acron running? set ACRON_ADDR to use another address): %w", cfg.Addr, err)
	}
	srv := &http.Server{
		Handler:           server.New(svc, token, cfg.Addr),
		ReadHeaderTimeout: 10 * time.Second,
	}
	logger.Info("acron started", "version", version(), "addr", cfg.BaseURL(), "home", cfg.Home, "timezone", time.Local.String(), "pid", os.Getpid())
	ready <- nil

	schedDone := make(chan error, 1)
	go func() { schedDone <- sched.Run(ctx) }()
	watchDone := make(chan struct{})
	go func() { cat.Watch(ctx); close(watchDone) }()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
	case err := <-srvDone:
		return fmt.Errorf("http server: %w", err)
	case err := <-schedDone:
		if err != nil {
			return fmt.Errorf("scheduler: %w", err)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("http shutdown", "err", err)
	}
	<-schedDone
	<-watchDone
	logger.Info("acron stopped")
	return nil
}
