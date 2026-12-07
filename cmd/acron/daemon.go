package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/netutil"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
	"github.com/ikawaha/acron/internal/notify"
	"github.com/ikawaha/acron/internal/scheduler"
	"github.com/ikawaha/acron/internal/server"
	jobsvc "github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/supervise"
	"github.com/ikawaha/acron/internal/telemetry"
)

// cmdDaemon runs the daemon until it is interrupted or terminated: by the
// service manager (launchd, systemd) with SIGTERM, or in a terminal.
func cmdDaemon(cfg *config.Config, _ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ready := make(chan error, 1)
	return runDaemon(ctx, cfg, ready)
}

// tcpRetryInterval is how often the daemon tries to listen on the TCP
// address that another process uses.
var tcpRetryInterval = 30 * time.Second

// maxConns is how many connections each listener of the daemon serves at a
// time; the others wait to be accepted.
const maxConns = 64

// newHTTPServer is a server of the daemon, with limits on slow clients:
// the time to send the headers and the body, the size of the headers, and
// how long an idle connection stays. There is no limit on the time to write
// the response, since a dry run waits for its check (up to an hour).
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
}

// loopbackAddr refuses an address of the daemon that is not on the loopback
// interface: the dashboard and the API speak plain HTTP, so the token would
// cross the network as it is.
func loopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("ACRON_ADDR %q: give host:port, such as 127.0.0.1:7319: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("ACRON_ADDR %q: acron listens only on the loopback interface (127.0.0.1, ::1 or localhost); its API and dashboard speak plain HTTP with the token", addr)
}

// runDaemon runs the scheduler and the HTTP server until ctx is canceled.
// It sends nil to ready once it listens, or the error that kept it from starting.
func runDaemon(ctx context.Context, cfg *config.Config, ready chan<- error) (err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer func() {
		if err != nil {
			select {
			case ready <- err:
			default:
			}
		}
	}()
	// The CLI and the MCP relay reach the daemon on the socket only, which
	// tells who the peer is: without it, no client could.
	if !localsock.Supported {
		return errors.New("acron runs its daemon on macOS, Linux and Windows only: this system has no socket for the CLI to reach the daemon on")
	}
	// In server mode a proxy in front of the daemon ends TLS and passes the
	// requests of the team: then it may listen on another address.
	public, err := cfg.Server()
	if err != nil {
		return err
	}
	if !public.On() {
		if err := loopbackAddr(cfg.Addr); err != nil {
			return fmt.Errorf("%w (to serve a team through a proxy that ends TLS, set server.url in %s)", err, cfg.FilePath())
		}
	} else if _, _, err := net.SplitHostPort(cfg.Addr); err != nil {
		return fmt.Errorf("ACRON_ADDR %q: give host:port: %w", cfg.Addr, err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	secured, err := cfg.SecureHome()
	if err != nil {
		return err
	}
	unlock, err := lockHome(cfg.Home)
	if err != nil {
		return err
	}
	defer unlock()
	tz, loc, err := cfg.EnsureTimezone()
	if err != nil {
		return fmt.Errorf("time zone: %w", err)
	}
	if loc != nil && loc.String() != time.Local.String() {
		time.Local = loc // before any goroutine reads it
	}
	logFile, err := os.OpenFile(filepath.Join(cfg.Home, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	// The log goes to daemon.log, and also over OTLP once the telemetry starts.
	fileLog := slog.NewTextHandler(io.MultiWriter(os.Stderr, logFile), nil)
	logTee := telemetry.NewTee(fileLog)
	logger := slog.New(logTee)
	for _, f := range secured {
		logger.Warn("others could read the data of acron; took away their permissions", "change", f)
	}
	slog.SetDefault(logger)
	// The errors of OTel go to daemon.log only, not over OTLP too.
	telemetry.LogErrors(fileLog)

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
	lang, err := cfg.Lang()
	if err != nil {
		return fmt.Errorf("lang: %w", err)
	}
	name, err := cfg.Name()
	if err != nil {
		return fmt.Errorf("name: %w", err)
	}
	notifier := &notify.Notifier{Store: st, Log: logger, Repeat: nset.Repeat, Lang: lang, Missed: nset.Missed}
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
	historyDays, set, err := cfg.HistoryDays()
	if err != nil {
		return fmt.Errorf("history_days: %w", err)
	}
	if !set {
		historyDays = store.DefaultHistoryDays
	}
	// Jobs get the variables config.yaml allows, not the secrets that the
	// shell which started the daemon may have.
	jobEnv, err := cfg.JobEnv()
	if err != nil {
		return fmt.Errorf("env: %w", err)
	}
	env, dropped := jobEnv.Filter(os.Environ())
	if len(dropped) > 0 {
		sort.Strings(dropped)
		logger.Info("jobs do not get these variables of the environment; add them to env.pass of config.yaml to pass them", "names", strings.Join(dropped, ","))
	}
	maxOutput, err := cfg.MaxOutput()
	if err != nil {
		return fmt.Errorf("log: %w", err)
	}
	// The processes of runs run under a supervisor (acron supervise), apart
	// from the daemon, unless config.yaml says supervise: false; on
	// Windows, from the daemon.
	var supervisor string
	if on, err := cfg.Supervise(); err != nil {
		return fmt.Errorf("supervise: %w", err)
	} else if on && supervise.Supported {
		if supervisor, err = os.Executable(); err != nil {
			return fmt.Errorf("find the acron executable for the supervisors of runs: %w", err)
		}
	}
	// Telemetry goes out over OTLP/HTTP when an endpoint is set.
	endpoint, err := cfg.TelemetryEndpoint()
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	// The gauges read the scheduler, which is made below, from the reader of
	// the metrics.
	var schedRef atomic.Pointer[scheduler.Scheduler]
	tel, err := telemetry.Start(ctx, endpoint, version(), name, func(ctx context.Context) (map[string]int, map[string]int, int, error) {
		groups, err := st.ListGroups(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
		queued, err := st.QueuedRuns(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
		limit := make(map[string]int, len(groups))
		for _, g := range groups {
			limit[g.Name] = g.MaxConcurrent
		}
		used := map[string]int{}
		if sc := schedRef.Load(); sc != nil {
			used = sc.Snapshot().Usage
		}
		return used, limit, len(queued), nil
	}, telemetry.WithTraceSalt(traceSalt(ctx, st, logger)))
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	if tel != nil {
		to := endpoint
		if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || to == "" {
			to = "the OTEL_EXPORTER_OTLP_* variables"
		}
		logTee.Set(tel.LogHandler())
		logger.Info("sending telemetry over OTLP/HTTP", "to", to)
		defer func() {
			logTee.Set(nil) // the records go on to daemon.log only
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := tel.Shutdown(sctx); err != nil {
				logger.Warn("send the last telemetry", "err", err)
			}
		}()
	}
	runner := &scheduler.Runner{LogDir: cfg.LogDir(), StateDir: filepath.Join(cfg.Home, "state"), ClaudeBin: os.Getenv("ACRON_CLAUDE"), Env: env, Log: logger,
		MaxOutput: maxOutput, Supervisor: supervisor}
	sched := scheduler.New(st, runner, logger, scheduler.WithHistory(history), scheduler.WithHistoryDays(historyDays), scheduler.WithLang(lang),
		scheduler.WithFinished(func(j *store.Job, run *store.Run, before store.FailureState) {
			notifier.RunFinished(context.Background(), j, run, before)
		}),
		scheduler.WithStarted(notifier.RunStarted),
		scheduler.WithEnded(func(j *store.Job, run *store.Run) {
			tel.RunFinished(j, run)
			notifier.RunEnded(j, run)
		}),
		scheduler.WithRunContext(tel.RunContext))
	schedRef.Store(sched)
	cat.OnChange(sched.Wake)
	var srv *server.Server
	var tcpUp atomic.Bool
	// An older unit stops the supervisors with the daemon.
	unitStops := supervisor != "" && unitStopsRuns(cfg)
	if unitStops {
		logger.Warn("the systemd unit stops the runs going on with the daemon; run acron install && acron restart to write it again with KillMode=process")
	}
	warnings := func() []*genjobs.DaemonWarning {
		var w []*genjobs.DaemonWarning
		if !tcpUp.Load() {
			w = append(w, &genjobs.DaemonWarning{Kind: "dashboard_unavailable",
				Message: fmt.Sprintf("another process uses %s, so the dashboard cannot be opened; acron tries again every 30 seconds (the CLI and MCP work)", cfg.Addr)})
		}
		if unitStops {
			w = append(w, &genjobs.DaemonWarning{Kind: "unit_stops_runs",
				Message: "the systemd unit of acron is one of an older acron: a stop or a restart of it stops the runs going on with the daemon; run `acron install && acron restart` to write it again (with KillMode=process), so that a restart keeps them going"})
		}
		if t := srv.LastTCPMCP(); !t.IsZero() {
			w = append(w, &genjobs.DaemonWarning{Kind: "mcp_over_tcp",
				Message: fmt.Sprintf("an MCP client sent the token to %s/mcp (last at %s), as a registration of an older acron does, and the address refuses the token; run `acron mcp -add` again, once without CLAUDE_CONFIG_DIR (the default configuration, ~/.claude.json) and once with each CLAUDE_CONFIG_DIR you use", cfg.BaseURL(), t.Format("01-02 15:04"))})
		}
		return w
	}
	svc := jobsvc.New(st, cat, sched, jobsvc.Options{Home: cfg.Home, LogDir: cfg.LogDir(), Version: version(),
		Lang: lang, Timezone: tz, History: history, HistoryDays: historyDays, Warnings: warnings})

	srv = server.New(svc, token, cfg.Addr, st)
	srv.SetAPIKeys(st)
	srv.SetAudit(st)
	if public.On() {
		srv.SetPublic(public.Host, public.Origin(), public.Secure())
		srv.SetRoles(public.RoleOf)
		if public.ALB != nil {
			srv.SetUsers(public.ALB.Region, public.ALB.Signer, public.RoleOf)
		}
		if o := public.OIDC; o != nil {
			srv.SetOIDC(o.Issuer, o.ClientID, o.ClientSecret, o.HostedDomain, public.Origin())
			// The people of the provider use the MCP too, through clients
			// such as Claude Code, with OAuth tokens of acron.
			srv.SetOAuth(st, public.MCPRoleOf)
			srv.SetMCPClients(public.MCPClients, public.MCPRegistration)
			if n, err := srv.PruneOAuthPeople(ctx); err != nil {
				logger.Warn("cannot take back the OAuth tokens of the people not in server.users", "error", err)
			} else if n > 0 {
				logger.Info("took back the OAuth tokens of the people not in server.users", "families", n)
			}
			go func() {
				// A client of CIMD needs the daemon to fetch its
				// document: tell at the start if it cannot.
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				for id, err := range srv.ProbeMCPClients(ctx) {
					logger.Warn("cannot take the MCP client by its document (CIMD): let the daemon reach it, or give server.mcp.registration: true", "client", id, "error", err)
				}
			}()
		}
		if (public.ALB != nil || public.OIDC != nil) && len(public.Writers)+len(public.Readers) == 0 {
			logger.Warn("server.alb or server.oidc is set but server.users is empty: nobody who logs in may use acron")
		}
		logger.Info("server mode: the daemon takes the requests of a proxy that ends TLS", "url", public.URL.String(), "addr", cfg.Addr)
	}
	srv.SetHealth(svc.Health)
	srv.SetName(name)
	srv.SetShutdown(stop) // over the socket only: acron stop on Windows
	// acron stop, restart and uninstall say what the stop that follows does
	// with the runs under supervisors.
	srv.SetPrepareStop(func(keepRuns bool) {
		sched.KeepRuns(keepRuns, time.Now().Add(2*time.Minute))
		if keepRuns {
			logger.Info("the next stop keeps the runs going on under their supervisors")
		} else {
			logger.Info("the next stop stops the runs going on")
		}
	})
	httpSrv := newHTTPServer(srv.Handler())
	servers := []*http.Server{httpSrv}
	srvDone := make(chan error, 2)

	// The socket first: it tells whether another daemon runs on the data
	// directory.
	localLn, err := localsock.Listen(cfg.SocketPath(), logger)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.SocketPath(), err)
	}
	servers = append(servers, newHTTPServer(srv.LocalHandler()))
	serveTCP := func(ln net.Listener) {
		tcpUp.Store(true)
		go func() { srvDone <- httpSrv.Serve(netutil.LimitListener(ln, maxConns)) }()
	}
	retryDone := make(chan struct{})
	if ln, err := net.Listen("tcp", cfg.Addr); err == nil {
		serveTCP(ln)
		close(retryDone)
	} else {
		// Another process holds the port. The clients do not send the token
		// there, so acron runs on the socket, without the dashboard, tells
		// of it, and takes the port when it is free.
		logger.Warn("cannot listen on the TCP address; running without the dashboard, trying again every 30 seconds", "addr", cfg.Addr, "err", err)
		if nset.OS {
			_ = notify.ShowOS("acron", "the dashboard is not available", "another process uses "+cfg.Addr+"; acron runs and tries again every 30 seconds")
		}
		go func() {
			defer close(retryDone)
			t := time.NewTicker(tcpRetryInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				if ln, err := net.Listen("tcp", cfg.Addr); err == nil {
					logger.Info("listening on the TCP address; the dashboard is available", "addr", cfg.Addr)
					serveTCP(ln)
					return
				}
			}
		}()
	}
	if localLn != nil {
		go func() { srvDone <- servers[1].Serve(netutil.LimitListener(localLn, maxConns)) }()
	}
	logger.Info("acron started", "version", version(), "addr", cfg.BaseURL(), "home", cfg.Home, "timezone", time.Local.String(), "pid", os.Getpid())
	ready <- nil

	schedDone := make(chan error, 1)
	go func() { schedDone <- sched.Run(ctx) }()
	watchDone := make(chan struct{})
	go func() { cat.Watch(ctx); close(watchDone) }()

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
	stop() // the retry of the TCP address ends with ctx
	<-retryDone
	for _, hs := range servers {
		if err := hs.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("http shutdown", "err", err)
		}
	}
	os.Remove(cfg.SocketPath())
	<-schedDone
	<-watchDone
	logger.Info("acron stopped")
	return nil
}

// traceSalt is the random value the IDs of the traces of runs follow from,
// kept in the database: made and kept at the first start, so that a run
// taken back by a daemon started again keeps its trace. nil, for a value of
// this start only, when the database cannot keep it.
func traceSalt(ctx context.Context, st *store.Store, logger *slog.Logger) []byte {
	v, err := st.Setting(ctx, store.SettingTraceSalt)
	if b, derr := hex.DecodeString(v); err == nil && derr == nil && len(b) == telemetry.SaltSize {
		return b
	}
	b := make([]byte, telemetry.SaltSize)
	if _, err := rand.Read(b); err != nil {
		return nil
	}
	if err := st.SetSetting(ctx, store.SettingTraceSalt, hex.EncodeToString(b)); err != nil {
		logger.Warn("keep the value the traces follow from; a run taken back after a restart gets another trace", "err", err)
		return nil
	}
	return b
}
