package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/spaces"
)

// DefaultReloadInterval is how often the config file is checked for changes.
const DefaultReloadInterval = 5 * time.Second

// host owns the running spaces and applies configs to them. A config is
// applied as a whole: new spaces are started first, then the served state
// (keys and spaces) is swapped atomically, then removed spaces are stopped.
type host struct {
	base     *config.Config // startup config: environment-derived settings never change
	version  string
	log      *slog.Logger
	metrics  *metrics.Metrics
	hub      *spaces.Hub
	admins   atomic.Pointer[auth.Registry]         // admin keys; they authenticate on the admin listener only
	accounts atomic.Pointer[[]config.AdminAccount] // admin accounts; same scope as admins
	loopCtx  context.Context

	reloadMu sync.Mutex // one reload at a time, so an older file never lands after a newer one
	mu       sync.Mutex // serialises apply; guards the fields below
	running  map[string]*runner
	lastHash string // content hash of the last config file seen
}

// runner is one served space and its background loop.
type runner struct {
	app    *app
	space  *spaces.Space
	spec   config.SpaceSpec
	cancel context.CancelFunc
	done   chan struct{}
}

func newHost(loopCtx context.Context, base *config.Config, version string, log *slog.Logger, m *metrics.Metrics) *host {
	h := &host{
		base: base, version: version, log: log, metrics: m, loopCtx: loopCtx,
		hub:      spaces.NewHub(&spaces.State{Auth: auth.NewRegistry(nil), Spaces: map[string]*spaces.Space{}}),
		running:  map[string]*runner{},
		lastHash: base.ConfigHash,
	}
	h.admins.Store(auth.NewRegistry(nil))
	h.accounts.Store(&[]config.AdminAccount{})
	return h
}

func (h *host) start(spec config.SpaceSpec, cfg *config.Config) (*runner, error) {
	a, svc, err := newSpace(h.loopCtx, cfg, spec, h.version, h.metrics, h.log)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(h.loopCtx)
	r := &runner{
		app: a, spec: spec, cancel: cancel, done: make(chan struct{}),
		space: &spaces.Space{Name: spec.Name, Description: spec.Description, API: svc, Ready: a.ready, HasZone: func(n string) bool { _, ok := a.zones.Get(n); return ok }},
	}
	go func() {
		defer close(r.done)
		a.loop(ctx)
	}()
	return r, nil
}

// stop ends a runner's loop and forgets its metrics. The data stays on disk.
func (h *host) stop(r *runner) {
	r.cancel()
	<-r.done
	h.metrics.DropSpace(r.spec.Name)
}

func (h *host) stopAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for name, r := range h.running {
		h.stop(r)
		delete(h.running, name)
	}
}

// invalidConfig marks an error that retrying the same file cannot fix.
type invalidConfig struct{ error }

// apply makes cfg the served configuration. On error nothing changes.
func (h *host) apply(cfg *config.Config) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	specs := cfg.SpaceSpecs()
	want := make(map[string]config.SpaceSpec, len(specs))
	for _, sp := range specs {
		want[sp.Name] = sp
	}

	// A kept space keeps serving the directory it started with, whatever the
	// new config says, so overlap is judged on those running directories.
	dirs := make(map[string]string, len(specs))
	for _, sp := range specs {
		dirs[sp.Name] = sp.Dir
		if r := h.running[sp.Name]; r != nil {
			dirs[sp.Name] = r.spec.Dir
		}
	}
	for i, a := range specs {
		for _, b := range specs[i+1:] {
			if config.DirsOverlap(dirs[a.Name], dirs[b.Name]) {
				return invalidConfig{fmt.Errorf("spaces %q and %q would serve equal or nested directories (%s, %s)", a.Name, b.Name, dirs[a.Name], dirs[b.Name])}
			}
		}
	}

	var started []*runner
	next := make(map[string]*runner, len(specs))
	for _, sp := range specs {
		if r := h.running[sp.Name]; r != nil {
			if filepath.Clean(r.spec.Dir) != filepath.Clean(sp.Dir) || !reflect.DeepEqual(r.spec.Zones, sp.Zones) {
				h.log.Warn("space dir or zones changed; not applied until restart", "space", sp.Name)
			}
			// The description is the only hot field; the service itself is kept.
			nr := *r
			nr.spec.Description = sp.Description
			nr.space = &spaces.Space{Name: sp.Name, Description: sp.Description, API: r.space.API, Ready: r.space.Ready, HasZone: r.space.HasZone}
			next[sp.Name] = &nr
			continue
		}
		r, err := h.start(sp, cfg)
		if err != nil {
			for _, s := range started {
				h.stop(s)
			}
			return err
		}
		started = append(started, r)
		next[sp.Name] = r
		h.log.Info("space started", "space", sp.Name, "dir", sp.Dir)
	}

	served := make(map[string]*spaces.Space, len(next))
	for n, r := range next {
		served[n] = r.space
	}
	entries := make([]auth.Entry, 0)
	for _, k := range cfg.KeySpecs() {
		entries = append(entries, auth.Entry{User: k.User, Key: k.Key, SHA256: k.SHA256, Spaces: k.Spaces, Expires: k.Expires, Disabled: k.Disabled})
	}
	h.hub.Swap(&spaces.State{Auth: auth.NewRegistry(entries), Spaces: served})
	admins := make([]auth.Entry, 0, len(cfg.Admins))
	for _, a := range cfg.Admins {
		exp, _ := config.ParseExpires(a.Expires)
		admins = append(admins, auth.Entry{User: "admin", Key: a.Name, SHA256: a.SHA256, Expires: exp})
	}
	h.admins.Store(auth.NewRegistry(admins))
	accts := append([]config.AdminAccount(nil), cfg.AdminAccounts...)
	h.accounts.Store(&accts)

	// Copies share the original's done channel and cancel func, so the removed
	// ones are looked up in the old map.
	for name, r := range h.running {
		if _, keep := want[name]; !keep {
			h.stop(r)
			h.log.Info("space removed; its data stays on disk", "space", name, "dir", r.spec.Dir)
		}
	}
	h.running = next
	return nil
}

// spaceData returns the directory and write lock of the running space name,
// for backups through the admin interface.
func (h *host) spaceData(name string) (admin.SpaceData, bool) {
	h.mu.Lock()
	r := h.running[name]
	h.mu.Unlock()
	if r == nil {
		return admin.SpaceData{}, false
	}
	return admin.SpaceData{Dir: r.spec.Dir, WithLock: r.app.store.WithWriteLock}, true
}

// reload re-reads the config file and applies it. A poll skips unchanged
// content; force (SIGHUP, Control.Reload) applies it regardless. An invalid
// file leaves the running configuration untouched.
func (h *host) reload(force bool) error {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	raw, err := os.ReadFile(h.base.ConfigFile)
	if err != nil {
		h.metrics.ConfigReload("error")
		h.log.Error("config reload: read failed; keeping the running configuration", "err", err.Error())
		return fmt.Errorf("read config: %w", err)
	}
	hash := config.Hash(raw)
	h.mu.Lock()
	same := hash == h.lastHash
	h.mu.Unlock()
	if same && !force {
		return nil
	}
	// Content that can never apply is remembered so it is not retried and
	// logged on every poll; a transient failure (a space that failed to
	// start) is retried by the next poll.
	remember := func() {
		h.mu.Lock()
		h.lastHash = hash
		h.mu.Unlock()
	}
	cfg, err := h.base.Parse(raw)
	if err != nil {
		remember()
	} else if err = h.apply(cfg); err != nil {
		if _, bad := err.(invalidConfig); bad {
			remember()
		}
	} else {
		remember()
	}
	if err != nil {
		h.metrics.ConfigReload("error")
		h.log.Error("config reload failed; keeping the running configuration", "err", err.Error())
		return err
	}
	h.metrics.ConfigReload("ok")
	h.log.Info("config reloaded", "spaces", len(cfg.SpaceSpecs()), "keys", len(cfg.KeySpecs()))
	return nil
}

// watch polls the config file every interval and reloads on SIGHUP.
func (h *host) watch(ctx context.Context, interval time.Duration, hup <-chan os.Signal) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = h.reload(false)
		case <-hup:
			_ = h.reload(true)
		}
	}
}

// Control lets an embedder (such as the admin API) act on a running server.
// Pass a *Control in Options; it is bound when the server starts.
type Control struct{ h *host }

// Reload re-reads the config file now, validates it and applies it, returning
// the validation or startup error of an invalid file (the previous
// configuration then stays in effect). It fails if the server is not running.
func (c *Control) Reload() error {
	if c == nil || c.h == nil {
		return fmt.Errorf("server is not running")
	}
	return c.h.reload(true)
}
