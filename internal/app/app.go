// Package app wires config, index, store, service and HTTP server together
// and runs the background loops (index scan, external-change commits).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/mcpsrv"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/server"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/internal/store"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const (
	shutdownTimeout = 10 * time.Second
	minReadyWindow  = 30 * time.Second
)

// Options are hooks for tests and embedders.
type Options struct {
	// Listener, if set, is used instead of listening on cfg.Listen. The
	// server takes ownership and closes it on shutdown.
	Listener net.Listener
	// AdminListener, if set, is used instead of listening on cfg.AdminListen.
	// The server takes ownership and closes it on shutdown.
	AdminListener net.Listener
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// ReloadInterval is how often the catalog is checked for changes made by
	// other processes (default catalog.DefaultWatchInterval).
	ReloadInterval time.Duration
	// MetricsListener, if set, serves /metrics instead of listening on
	// cfg.MetricsListen. The server takes ownership and closes it.
	MetricsListener net.Listener
	// Control, if set, is bound to the running server so embedders can act on it.
	Control *Control
}

// Run starts obs-srv and blocks until ctx is cancelled, then shuts down
// gracefully.
func Run(ctx context.Context, cfg *config.Config, version string) error {
	return RunWith(ctx, cfg, version, Options{})
}

// RunWith is Run with explicit Options.
func RunWith(ctx context.Context, cfg *config.Config, version string, opts Options) error {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	closeListeners := func() {
		for _, l := range []net.Listener{opts.Listener, opts.AdminListener, opts.MetricsListener} {
			if l != nil {
				_ = l.Close()
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		closeListeners()
		return err
	}
	m := metrics.New()
	cat, err := catalog.Open(ctx, catalog.Options{DataDir: cfg.DataDir, Logger: log, Hooks: catalog.Hooks{
		Change:  func(op, result string, _ time.Duration) { m.CatalogChange(op, result) },
		Refresh: m.CatalogRefresh,
	}})
	if err != nil {
		closeListeners()
		return err
	}
	defer cat.Close()
	// The applier is set first, so a seed import prepares its vaults before
	// it commits: a seed whose vaults cannot be served is never committed.
	h := newHost(loopCtx, cfg, version, log, m)
	cat.SetApplier(h)
	// Before any vault starts: put back a vault an interrupted import left
	// half swapped, and clear old staging directories.
	snap, err := cat.Load(ctx)
	if err != nil {
		closeListeners()
		return err
	}
	recoverInterruptedImports(cfg, snap.Vaults, log)
	adminOn := opts.AdminListener != nil || cfg.AdminEnabled()
	if err := Bootstrap(ctx, cfg, cat, log, true, adminOn); err != nil {
		closeListeners()
		h.stopAll()
		return err
	}
	if _, err := cat.Refresh(ctx); err != nil {
		closeListeners()
		h.stopAll()
		return err
	}
	if opts.Control != nil {
		opts.Control.h, opts.Control.cat = h, cat
	}
	ln := opts.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", cfg.Listen); err != nil {
			h.stopAll()
			if opts.AdminListener != nil {
				_ = opts.AdminListener.Close()
			}
			return fmt.Errorf("listen %s: %w", cfg.Listen, err)
		}
	}
	adminLn := opts.AdminListener
	if adminLn == nil && cfg.AdminListen != "" && cfg.AdminListen != "off" {
		var err error
		if adminLn, err = net.Listen("tcp", cfg.AdminListen); err != nil {
			_ = ln.Close()
			h.stopAll()
			return fmt.Errorf("listen admin %s: %w", cfg.AdminListen, err)
		}
	}
	// "localhost" passed the string check; what it resolved to is what counts.
	if adminLn != nil {
		switch {
		case !cfg.AdminAllowPublished:
			if err := requireLoopback(adminLn); err != nil {
				_ = adminLn.Close()
				_ = ln.Close()
				h.stopAll()
				return err
			}
		case !isLoopback(adminLn):
			log.Warn("the admin interface listens on a non-loopback address because OBS_ADMIN_ALLOW_PUBLISHED is set; "+
				"publish this port only on a host loopback address (for example 127.0.0.1:6066:6066 in Docker), never on all interfaces: "+
				"the admin credentials and the failed-login limit are then its only protection",
				"addr", adminLn.Addr().String())
		}
	}
	mln := opts.MetricsListener
	if mln == nil && cfg.MetricsListen != "" {
		var err error
		if mln, err = net.Listen("tcp", cfg.MetricsListen); err != nil {
			_ = ln.Close()
			if adminLn != nil {
				_ = adminLn.Close()
			}
			h.stopAll()
			return fmt.Errorf("listen metrics %s: %w", cfg.MetricsListen, err)
		}
	}
	handler := server.New(h.hub, server.Options{
		Auth:           h.hub,
		AllowedHosts:   cfg.AllowedHosts,
		AllowedOrigins: cfg.AllowedOrigins,
		MCP:            mcpsrv.NewHandler(h.hub, version),
		Ready:          h.hub.Ready,
		Version:        version,
		Metrics:        m,
		Logger:         log,
	})
	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	var adminSrv *http.Server
	if adminLn != nil {
		adminSrv = &http.Server{
			Handler: admin.New(admin.Deps{
				Catalog:      cat,
				Admins:       func() *auth.Registry { return h.admins.Load() },
				Accounts:     func() []catalog.AdminAccount { return *h.accounts.Load() },
				Vault:        h.vaultData,
				Import:       h.importVault,
				ImportLimits: admin.Limits{MaxBytes: cfg.ImportMaxBytes, MaxFiles: cfg.ImportMaxFiles},
				Metrics:      m, Logger: log,
			}),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
	}
	// Changes other processes make (the local obs-srv commands) are picked
	// up within the interval.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := cat.Watch(loopCtx, opts.ReloadInterval); err != nil {
			log.Error("catalog watch stopped; changes by local commands apply after a restart", "err", err.Error())
		}
	}()

	// /metrics names vaults and users, so it has its own listener, off the
	// API port (loopback by default).
	var metricsSrv *http.Server
	if mln != nil {
		mux := http.NewServeMux()
		mux.Handle(api.PathMetrics, m.Handler())
		metricsSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = metricsSrv.Serve(mln) }()
		log.Info("metrics listening", "addr", mln.Addr().String())
	}
	serveErr := make(chan error, 2)
	go func() { serveErr <- httpSrv.Serve(ln) }()
	if adminSrv != nil {
		go func() { serveErr <- adminSrv.Serve(adminLn) }()
		log.Info("admin listening", "addr", adminLn.Addr().String())
	}
	log.Info("listening", "addr", ln.Addr().String(), "read_only", cfg.ReadOnly, "version", version, "vaults", len(h.hub.State().Vaults))

	var runErr error
	select {
	case runErr = <-serveErr:
	case <-ctx.Done():
	}
	// Whichever listener stopped first, stop the other one too.
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	for _, srv := range []*http.Server{httpSrv, adminSrv} {
		if srv == nil {
			continue
		}
		if err := srv.Shutdown(shutCtx); err != nil {
			log.Warn("graceful shutdown incomplete, closing", "err", err.Error())
			_ = srv.Close()
		}
	}
	cancel()
	if runErr == nil {
		runErr = <-serveErr
	}
	stopLoop()
	wg.Wait()
	h.stopAll()
	if metricsSrv != nil {
		_ = metricsSrv.Close()
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		return nil
	}
	return runErr
}

func isLoopback(ln net.Listener) bool {
	a, ok := ln.Addr().(*net.TCPAddr)
	return ok && a.IP.IsLoopback()
}

// requireLoopback fails unless ln is bound to a loopback IP.
func requireLoopback(ln net.Listener) error {
	if isLoopback(ln) {
		return nil
	}
	return fmt.Errorf("admin listener is bound to %s, which is not a loopback address; refusing to serve the admin interface there", ln.Addr())
}

// app is one vault: its index, store and background loop state.
type app struct {
	name    string
	cfg     *config.Config // startup settings (scan interval, read-only, ...)
	log     *slog.Logger
	spaces  *space.Set
	ix      *index.Index
	store   *store.Store
	metrics *metrics.Metrics

	lastScan    atomic.Int64 // unix nanos of the last successful scan
	lastExtScan time.Time    // last CommitExternal run (loop goroutine only)
	lastMaint   time.Time    // last git maintenance run (loop goroutine only)
	metricsSnap *index.Snapshot
	readyWindow time.Duration
}

// newVault creates the vault directory if needed, initialises git, builds the
// index and returns the vault with the service that fronts it. The vault is
// ready to serve but its loop is not running yet.
func newVault(ctx context.Context, cfg *config.Config, spec vaultSpec, version string, m *metrics.Metrics, log *slog.Logger) (*app, service.API, error) {
	log = log.With("vault", spec.Name)
	spaces, err := space.NewSet(spec.Spaces)
	if err != nil {
		return nil, nil, fmt.Errorf("vault %s: spaces: %w", spec.Name, err)
	}
	a := &app{
		name: spec.Name, cfg: cfg, log: log, spaces: spaces, metrics: m,
		readyWindow: max(minReadyWindow, 10*cfg.ScanInterval),
	}
	g := gitx.New(spec.Dir)
	a.ix = index.New(spec.Dir, spaces)
	a.store = store.New(spec.Dir, spaces, g, a.ix.Current, store.Options{
		ExternalAuthor: cfg.ExternalAuthor,
		Phase:          func(phase string, d time.Duration) { m.WritePhase(phase, d.Seconds()) },
	})
	if !cfg.ReadOnly {
		if err := a.store.Init(ctx); err != nil {
			m.GitError("init")
			return nil, nil, fmt.Errorf("vault %s: init vault: %w", spec.Name, err)
		}
	}

	if !cfg.ReadOnly {
		// Writes must land in this vault's own repository.
		if ok, err := g.IsRoot(ctx); err != nil || !ok {
			return nil, nil, fmt.Errorf("vault %s: %s is not the top level of a git repository (err %v)", spec.Name, spec.Dir, err)
		}
	}
	var svcGit service.Git
	if ok, err := g.IsRepo(ctx); err != nil {
		m.GitError("is_repo")
		return nil, nil, fmt.Errorf("vault %s: check git repository: %w", spec.Name, err)
	} else if ok {
		svcGit = g
	} else {
		log.Warn("vault is not a git repository; commit info is unavailable")
	}

	start := time.Now()
	if err := a.ix.Rebuild(ctx); err != nil {
		return nil, nil, fmt.Errorf("vault %s: build index: %w", spec.Name, err)
	}
	m.SetRebuildSeconds(spec.Name, time.Since(start).Seconds())
	a.lastScan.Store(time.Now().UnixNano())
	a.updateIndexMetrics()

	loc := time.Local
	if cfg.Timezone != "" {
		l, err := time.LoadLocation(cfg.Timezone)
		if err != nil {
			return nil, nil, fmt.Errorf("timezone %q: %w", cfg.Timezone, err)
		}
		loc = l
	}
	svc := service.New(service.Deps{
		Vault:    spec.Name,
		Location: loc,
		Index:    a.ix, Store: a.store, Git: svcGit, Spaces: spaces,
		Root: spec.Dir, ReadOnly: cfg.ReadOnly, MaxReadBytes: cfg.MaxReadBytes,
		Version: version, ExternalAuthor: cfg.ExternalAuthor,
		LastScan: a.lastScanTime, Metrics: m, Logger: log,
	})
	return a, svc, nil
}

func (a *app) lastScanTime() time.Time { return time.Unix(0, a.lastScan.Load()) }

// ready reports whether the index exists and was refreshed recently.
func (a *app) ready() (bool, string) {
	if a.ix.Current() == nil {
		return false, "index not built"
	}
	if age := time.Since(a.lastScanTime()); age > a.readyWindow {
		return false, fmt.Sprintf("last successful scan %s ago", age.Round(time.Second))
	}
	return true, ""
}

// loop rescans the vault and commits out-of-band edits until ctx ends.
// Errors are logged and counted; the loop never exits because of them.
func (a *app) loop(ctx context.Context) {
	t := time.NewTicker(a.cfg.ScanInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.tick(ctx)
		}
	}
}

func (a *app) tick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			a.log.Error("background tick panicked", "panic", r)
		}
	}()
	changed := a.scan(ctx)
	if !a.cfg.ReadOnly && a.needExternalCheck(changed) {
		a.lastExtScan = time.Now()
		hash, paths, err := a.store.CommitExternal(ctx, a.cfg.ExternalQuiet, time.Now())
		switch {
		case err != nil:
			if ctx.Err() == nil {
				a.metrics.GitError("commit_external")
				a.log.Error("commit external changes failed", "err", err.Error())
			}
		case hash != "":
			a.metrics.ExternalCommit()
			a.log.Info("committed external changes", "commit", hash, "files", len(paths))
			a.scan(ctx)
		}
	}
	a.maintain(ctx)
	a.updateIndexMetrics()
}

// maintainEvery spaces out `git maintenance run --auto`, which commits no
// longer trigger themselves (see gitx.CommitIndexed).
const maintainEvery = 10 * time.Minute

func (a *app) maintain(ctx context.Context) {
	if a.cfg.ReadOnly || time.Since(a.lastMaint) < maintainEvery {
		return
	}
	a.lastMaint = time.Now()
	if err := a.store.Maintain(ctx); err != nil && ctx.Err() == nil {
		a.metrics.GitError("maintenance")
		a.log.Error("git maintenance failed", "err", err.Error())
	}
}

// externalRecheck bounds how long an out-of-band edit the index cannot see
// (hidden directories such as .obsidian/, or a change a write's own rescan
// absorbed) waits before git is asked about it.
const externalRecheck = 30 * time.Second

// needExternalCheck decides whether this tick should run CommitExternal, which
// takes the write lock and a git status. It is needed when the scan reported a
// change in a git-tracked space, when earlier rounds left paths in their quiet
// period, or, as a safety net, every externalRecheck.
func (a *app) needExternalCheck(changed []string) bool {
	if a.store.Pending() > 0 || time.Since(a.lastExtScan) >= externalRecheck {
		return true
	}
	for _, p := range changed {
		if a.spaces.Of(p).Git {
			return true
		}
	}
	return false
}

// scan rescans the index and returns the changed paths (nil on failure).
func (a *app) scan(ctx context.Context) []string {
	changed, err := a.ix.Scan(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Error("index scan failed", "err", err.Error())
		}
		return nil
	}
	a.lastScan.Store(time.Now().UnixNano())
	return changed
}

// updateIndexMetrics refreshes the index gauges. The per-space unresolved
// link count is only recomputed when the snapshot changed.
func (a *app) updateIndexMetrics() {
	snap := a.ix.Current()
	if snap == nil {
		return
	}
	lag := time.Since(a.lastScanTime()).Seconds()
	if snap == a.metricsSnap {
		a.metrics.SetIndex(a.name, len(snap.Notes), nil, lag)
		return
	}
	a.metricsSnap = snap
	unresolved := map[string]int{}
	for _, z := range a.spaces.All() {
		unresolved[z.Name] = 0
	}
	for src, links := range snap.Out {
		n := snap.Notes[src]
		if n == nil {
			continue
		}
		for _, l := range links {
			if l.Resolution.Kind == index.Unresolved {
				unresolved[n.Space]++
			}
		}
	}
	a.metrics.SetIndex(a.name, len(snap.Notes), unresolved, lag)
}
