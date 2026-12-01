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

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/mcpsrv"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/server"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/internal/store"
	"github.com/foolzzz/obs-srv/internal/zone"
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
	// Logger defaults to slog.Default().
	Logger *slog.Logger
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
	a, err := build(ctx, cfg, version, log)
	if err != nil {
		if opts.Listener != nil {
			_ = opts.Listener.Close()
		}
		return err
	}
	ln := opts.Listener
	if ln == nil {
		if ln, err = net.Listen("tcp", cfg.Listen); err != nil {
			return fmt.Errorf("listen %s: %w", cfg.Listen, err)
		}
	}

	httpSrv := &http.Server{
		Handler:           a.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	loopCtx, stopLoop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.loop(loopCtx)
	}()

	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()
	log.Info("listening", "addr", ln.Addr().String(), "read_only", cfg.ReadOnly, "version", version)

	var runErr error
	select {
	case runErr = <-serveErr:
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			log.Warn("graceful shutdown incomplete, closing", "err", err.Error())
			_ = httpSrv.Close()
		}
		cancel()
		runErr = <-serveErr
	}
	stopLoop()
	wg.Wait()
	if errors.Is(runErr, http.ErrServerClosed) {
		return nil
	}
	return runErr
}

// app holds the wired components shared by the HTTP handlers and the loop.
type app struct {
	cfg     *config.Config
	log     *slog.Logger
	zones   *zone.Set
	ix      *index.Index
	store   *store.Store
	metrics *metrics.Metrics
	handler http.Handler

	lastScan    atomic.Int64 // unix nanos of the last successful scan
	lastExtScan time.Time    // last CommitExternal run (loop goroutine only)
	lastMaint   time.Time    // last git maintenance run (loop goroutine only)
	metricsSnap *index.Snapshot
	readyWindow time.Duration
}

func build(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) (*app, error) {
	zones, err := zone.NewSet(cfg.Zones)
	if err != nil {
		return nil, fmt.Errorf("zones: %w", err)
	}
	m := metrics.New()
	a := &app{
		cfg: cfg, log: log, zones: zones, metrics: m,
		readyWindow: max(minReadyWindow, 10*cfg.ScanInterval),
	}
	g := gitx.New(cfg.VaultDir)
	a.ix = index.New(cfg.VaultDir, zones)
	a.store = store.New(cfg.VaultDir, zones, g, a.ix.Current, store.Options{
		ExternalAuthor: cfg.ExternalAuthor,
		Phase:          func(phase string, d time.Duration) { m.WritePhase(phase, d.Seconds()) },
	})
	if !cfg.ReadOnly {
		if err := a.store.Init(ctx); err != nil {
			m.GitError("init")
			return nil, fmt.Errorf("init vault: %w", err)
		}
	}

	var svcGit service.Git
	if ok, err := g.IsRepo(ctx); err != nil {
		m.GitError("is_repo")
		return nil, fmt.Errorf("check git repository: %w", err)
	} else if ok {
		svcGit = g
	} else {
		log.Warn("vault is not a git repository; commit info is unavailable")
	}

	start := time.Now()
	if err := a.ix.Rebuild(ctx); err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}
	m.SetRebuildSeconds(time.Since(start).Seconds())
	a.lastScan.Store(time.Now().UnixNano())
	a.updateIndexMetrics()

	loc := time.Local
	if cfg.Timezone != "" {
		l, err := time.LoadLocation(cfg.Timezone)
		if err != nil {
			return nil, fmt.Errorf("timezone %q: %w", cfg.Timezone, err)
		}
		loc = l
	}
	svc := service.New(service.Deps{
		Location: loc,
		Index:    a.ix, Store: a.store, Git: svcGit, Zones: zones,
		Root: cfg.VaultDir, ReadOnly: cfg.ReadOnly, MaxReadBytes: cfg.MaxReadBytes,
		Version: version, ExternalAuthor: cfg.ExternalAuthor,
		LastScan: a.lastScanTime, Metrics: m, Logger: log,
	})
	a.handler = server.New(svc, server.Options{
		Verifier:       auth.NewVerifier(cfg.CallerHashes()),
		AllowedHosts:   cfg.AllowedHosts,
		AllowedOrigins: cfg.AllowedOrigins,
		MCP:            mcpsrv.NewHandler(svc, version),
		Ready:          a.ready,
		Version:        version,
		Metrics:        m,
		Logger:         log,
	})
	return a, nil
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
// change in a git-tracked zone, when earlier rounds left paths in their quiet
// period, or, as a safety net, every externalRecheck.
func (a *app) needExternalCheck(changed []string) bool {
	if a.store.Pending() > 0 || time.Since(a.lastExtScan) >= externalRecheck {
		return true
	}
	for _, p := range changed {
		if a.zones.Of(p).Git {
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

// updateIndexMetrics refreshes the index gauges. The per-zone unresolved
// link count is only recomputed when the snapshot changed.
func (a *app) updateIndexMetrics() {
	snap := a.ix.Current()
	if snap == nil {
		return
	}
	lag := time.Since(a.lastScanTime()).Seconds()
	if snap == a.metricsSnap {
		a.metrics.SetIndex(len(snap.Notes), nil, lag)
		return
	}
	a.metricsSnap = snap
	unresolved := map[string]int{}
	for _, z := range a.zones.All() {
		unresolved[z.Name] = 0
	}
	for src, links := range snap.Out {
		n := snap.Notes[src]
		if n == nil {
			continue
		}
		for _, l := range links {
			if l.Resolution.Kind == index.Unresolved {
				unresolved[n.Zone]++
			}
		}
	}
	a.metrics.SetIndex(len(snap.Notes), unresolved, lag)
}
