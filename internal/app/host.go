package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/vaults"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// DefaultReloadInterval is how often the config file is checked for changes.
const DefaultReloadInterval = 5 * time.Second

// host owns the running vaults and applies configs to them. A config is
// applied as a whole: new vaults are started first, then the served state
// (keys and vaults) is swapped atomically, then removed vaults are stopped.
type host struct {
	base     *config.Config // startup config: environment-derived settings never change
	version  string
	log      *slog.Logger
	metrics  *metrics.Metrics
	hub      *vaults.Hub
	admins   atomic.Pointer[auth.Registry]         // admin keys; they authenticate on the admin listener only
	accounts atomic.Pointer[[]config.AdminAccount] // admin accounts; same scope as admins
	loopCtx  context.Context

	reloadMu sync.Mutex // one reload at a time, so an older file never lands after a newer one
	mu       sync.Mutex // serialises apply; guards the fields below
	running  map[string]*runner
	lastHash string // content hash of the last config file seen

	// importHook, if set, runs between the directory swap and the start of the
	// imported vault (a test seam: it can fail or stall that window).
	importHook func() error
}

// runner is one served vault and its background loop.
type runner struct {
	app    *app
	vault  *vaults.Vault
	spec   config.VaultSpec
	cancel context.CancelFunc
	done   chan struct{}
}

func newHost(loopCtx context.Context, base *config.Config, version string, log *slog.Logger, m *metrics.Metrics) *host {
	h := &host{
		base: base, version: version, log: log, metrics: m, loopCtx: loopCtx,
		hub:      vaults.NewHub(&vaults.State{Auth: auth.NewRegistry(nil), Vaults: map[string]*vaults.Vault{}}),
		running:  map[string]*runner{},
		lastHash: base.ConfigHash,
	}
	h.admins.Store(auth.NewRegistry(nil))
	h.accounts.Store(&[]config.AdminAccount{})
	return h
}

func (h *host) start(spec config.VaultSpec, cfg *config.Config) (*runner, error) {
	a, svc, err := newVault(h.loopCtx, cfg, spec, h.version, h.metrics, h.log)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(h.loopCtx)
	r := &runner{
		app: a, spec: spec, cancel: cancel, done: make(chan struct{}),
		vault: &vaults.Vault{Name: spec.Name, Description: spec.Description, API: svc, Ready: a.ready, HasSpace: func(n string) bool { _, ok := a.spaces.Get(n); return ok }},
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
	h.metrics.DropVault(r.spec.Name)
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
	specs := cfg.VaultSpecs()
	want := make(map[string]config.VaultSpec, len(specs))
	for _, sp := range specs {
		want[sp.Name] = sp
	}

	// A kept vault keeps serving the directory it started with, whatever the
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
				return invalidConfig{fmt.Errorf("vaults %q and %q would serve equal or nested directories (%s, %s)", a.Name, b.Name, dirs[a.Name], dirs[b.Name])}
			}
		}
	}

	var started []*runner
	next := make(map[string]*runner, len(specs))
	for _, sp := range specs {
		if r := h.running[sp.Name]; r != nil {
			if filepath.Clean(r.spec.Dir) != filepath.Clean(sp.Dir) || !reflect.DeepEqual(r.spec.Spaces, sp.Spaces) {
				h.log.Warn("vault dir or spaces changed; not applied until restart", "vault", sp.Name)
			}
			// The description is the only hot field; the service itself is kept.
			nr := *r
			nr.spec.Description = sp.Description
			nr.vault = &vaults.Vault{Name: sp.Name, Description: sp.Description, API: r.vault.API, Ready: r.vault.Ready, HasSpace: r.vault.HasSpace}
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
		h.log.Info("vault started", "vault", sp.Name, "dir", sp.Dir)
	}

	served := make(map[string]*vaults.Vault, len(next))
	for n, r := range next {
		served[n] = r.vault
	}
	entries := make([]auth.Entry, 0)
	for _, k := range cfg.KeySpecs() {
		entries = append(entries, auth.Entry{User: k.User, Key: k.Key, SHA256: k.SHA256, Vaults: k.Vaults, Expires: k.Expires, Disabled: k.Disabled})
	}
	h.hub.Swap(&vaults.State{Auth: auth.NewRegistry(entries), Vaults: served})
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
			h.log.Info("vault removed; its data stays on disk", "vault", name, "dir", r.spec.Dir)
		}
	}
	h.running = next
	return nil
}

// vaultData returns the directory and write lock of the running vault name,
// for backups through the admin interface.
func (h *host) vaultData(name string) (admin.VaultData, bool) {
	h.mu.Lock()
	r := h.running[name]
	h.mu.Unlock()
	if r == nil {
		return admin.VaultData{}, false
	}
	return admin.VaultData{
		Dir: r.spec.Dir, WithLock: r.app.store.WithWriteLock,
		Status: func() (bool, string, int) {
			ok, why := r.app.ready()
			notes := 0
			if snap := r.app.ix.Current(); snap != nil {
				notes = len(snap.Notes)
			}
			return ok, why, notes
		},
	}, true
}

// importVault makes the extracted directory tmp (on the same volume as the
// vault) the content of the running vault name, for the admin import. Only
// that vault stops serving, and only for the swap and the index rebuild; the
// others are untouched. Any failure puts the old directory back and starts the
// old vault again, so the vault is left as it was. The previous directory is
// returned as replaced when it held content and is kept next to the vault
// (force only: without force the vault had to be empty and nothing is kept).
func (h *host) importVault(ctx context.Context, name, tmp string, force bool) (replaced string, err error) {
	if h.base.ReadOnly {
		return "", api.Errorf(api.CodeReadOnly, "the server is read-only")
	}
	h.mu.Lock()
	defer h.mu.Unlock() // also keeps config reloads from running meanwhile
	old := h.running[name]
	if old == nil {
		return "", api.Errorf(api.CodeNotFound, "no vault %q", name)
	}
	dir := old.spec.Dir
	if !force {
		if empty, err := admin.VaultIsEmpty(ctx, dir); err != nil {
			return "", err
		} else if !empty {
			return "", api.Errorf(api.CodeConflict, "vault %q is not empty; import with force to replace it", name)
		}
	}
	served := h.hub.State()
	setServed := func(sp *vaults.Vault) {
		m := make(map[string]*vaults.Vault, len(served.Vaults)+1)
		for n, s := range served.Vaults {
			if n != name {
				m[n] = s
			}
		}
		if sp != nil {
			m[name] = sp
		}
		served = &vaults.State{Auth: h.hub.State().Auth, Vaults: m}
		h.hub.Swap(served)
	}

	setServed(nil) // this vault stops answering; the others carry on
	h.stop(old)    // its loop ends and no commit of external edits runs
	// The vault restarts with the configuration it was started with, not the
	// startup one (a reload may have changed it since).
	cfg := old.app.cfg
	restoreOld := func(cause error) (string, error) {
		nr, serr := h.start(old.spec, cfg)
		if serr != nil {
			h.log.Error("import: restarting the previous vault failed", "vault", name, "err", serr.Error())
			delete(h.running, name)
			return "", fmt.Errorf("%w; restarting the previous vault also failed: %v", cause, serr)
		}
		h.running[name] = nr
		setServed(nr.vault)
		return "", cause
	}

	// Nanoseconds in the name: two imports in one second never share it.
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	backup := filepath.Join(filepath.Dir(dir), "."+name+".replaced-"+stamp)
	// The staging directory was made 0700; a vault directory is 0755. Do it
	// before the first rename, so no failure can leave the swap half done.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return restoreOld(fmt.Errorf("set the mode of the staged vault: %w", err))
	}
	swapErr := old.app.store.WithWriteLock(ctx, func() error {
		if err := os.Rename(dir, backup); err != nil {
			return fmt.Errorf("move the current vault aside: %w", err)
		}
		if err := os.Rename(tmp, dir); err != nil {
			if rerr := os.Rename(backup, dir); rerr != nil {
				return fmt.Errorf("move the import into place: %w (and putting the old vault back failed: %v)", err, rerr)
			}
			return fmt.Errorf("move the import into place: %w", err)
		}
		return nil
	})
	if swapErr != nil {
		return restoreOld(swapErr)
	}
	var startErr error
	var nr *runner
	if h.importHook != nil {
		startErr = h.importHook()
	}
	if startErr == nil {
		nr, startErr = h.start(old.spec, cfg) // git init if needed, index rebuild
	}
	if startErr == nil {
		// A repository that opens is not necessarily one that works: check that
		// its HEAD resolves (when it has refs) and that status runs, now, while
		// the old vault can still be put back.
		if perr := probeRepo(ctx, dir); perr != nil {
			h.stop(nr)
			nr, startErr = nil, fmt.Errorf("the imported repository does not work: %w", perr)
		}
	}
	if startErr != nil {
		// Put the old content back: the import goes to a side directory.
		failed := filepath.Join(filepath.Dir(dir), "."+name+".import-failed-"+stamp)
		if err := os.Rename(dir, failed); err == nil {
			if err := os.Rename(backup, dir); err != nil {
				h.log.Error("import: putting the old vault back failed", "vault", name, "err", err.Error())
				return "", fmt.Errorf("start the imported vault: %w; the previous content is in %s", startErr, backup)
			}
			_ = os.RemoveAll(failed)
		}
		return restoreOld(fmt.Errorf("start the imported vault: %w", startErr))
	}
	h.running[name] = nr
	setServed(nr.vault)
	// What was replaced is only worth keeping when it held something.
	if empty, err := admin.VaultIsEmpty(ctx, backup); err == nil && empty {
		_ = os.RemoveAll(backup)
		return "", nil
	}
	return backup, nil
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
	// logged on every poll; a transient failure (a vault that failed to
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
	h.log.Info("config reloaded", "vaults", len(cfg.VaultSpecs()), "keys", len(cfg.KeySpecs()))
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

// staleStaging is how old a staging directory must be before startup removes
// it.
const staleStaging = 5 * time.Minute

// probeRepo checks that the git repository in dir works: when it has any ref,
// HEAD must resolve to a commit, and status must run.
func probeRepo(ctx context.Context, dir string) error {
	g := gitx.New(dir)
	refs, err := g.Run(ctx, "for-each-ref", "--count=1", "--format=%(refname)")
	if err != nil {
		return err
	}
	if refs != "" {
		if _, err := g.Run(ctx, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
			return fmt.Errorf("HEAD does not resolve to a commit: %w", err)
		}
	}
	if _, err := g.Run(ctx, "status", "--porcelain"); err != nil {
		return err
	}
	return nil
}

// recoverInterruptedImports runs at startup, before the vaults start. An
// import swaps a directory in with two renames (old aside, staging in); if the
// process died between them the vault directory is missing but its old content
// sits in a ".<vault>.replaced-*" directory next to it: put that back. It also
// removes staging directories (".<vault>.import-*", ".<vault>.import-failed-*")
// that an interrupted import left.
func recoverInterruptedImports(cfg *config.Config, log *slog.Logger) {
	if cfg.ReadOnly {
		return // a read-only server changes nothing on disk
	}
	for _, sp := range cfg.VaultSpecs() {
		parent := filepath.Dir(sp.Dir)
		staging, _ := filepath.Glob(filepath.Join(parent, "."+sp.Name+".import-*"))
		// A missing vault directory next to a staging directory and a replaced
		// one is the signature of a swap that died between its two renames. (A
		// missing directory alone, or a replaced one alone, is not: a vault can
		// be new, and kept replaced directories are the operator's.)
		if _, err := os.Stat(sp.Dir); errors.Is(err, os.ErrNotExist) && len(staging) > 0 {
			// The newest replaced directory is the one the interrupted import moved.
			olds, _ := filepath.Glob(filepath.Join(parent, "."+sp.Name+".replaced-*"))
			if len(olds) > 0 {
				sort.Strings(olds)
				newest := olds[len(olds)-1]
				if err := os.Rename(newest, sp.Dir); err != nil {
					log.Error("could not restore a vault after an interrupted import", "vault", sp.Name, "from", newest, "err", err.Error())
				} else {
					log.Warn("restored a vault after an interrupted import", "vault", sp.Name, "from", newest)
				}
			}
		}
		// Staging leftovers are garbage once they are old enough that no import of a
		// sibling process can still be using them.
		for _, pat := range []string{".import-*", ".import-failed-*"} {
			left, _ := filepath.Glob(filepath.Join(parent, "."+sp.Name+pat))
			for _, p := range left {
				if st, err := os.Stat(p); err != nil || time.Since(st.ModTime()) < staleStaging {
					continue
				}
				if err := os.RemoveAll(p); err == nil {
					log.Warn("removed a staging directory left by an interrupted import", "path", p)
				}
			}
		}
	}
}
