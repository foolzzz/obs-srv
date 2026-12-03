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
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/internal/vaults"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// host owns the running vaults and is the catalog's Applier: a catalog
// snapshot is prepared as a whole (new vaults and vaults whose spaces changed
// are built, with their directory, git repository and index, before the
// catalog commits), then made live at once (loops started and stopped, the
// served state swapped). A failed preparation leaves everything as it was.
type host struct {
	base     *config.Config // process settings; they never change
	version  string
	log      *slog.Logger
	metrics  *metrics.Metrics
	hub      *vaults.Hub
	admins   atomic.Pointer[auth.Registry]          // admin keys; they authenticate on the admin listener only
	accounts atomic.Pointer[[]catalog.AdminAccount] // admin accounts; same scope as admins
	loopCtx  context.Context

	// mu guards running. Prepare takes it and the prepared change releases
	// it on Commit or Abort, so nothing (an import) changes the running
	// vaults between the two. Lock order: the catalog's lock, then mu; code
	// holding mu never calls into the catalog.
	mu      sync.Mutex
	running map[string]*runner

	// importHook, if set, runs between the directory swap and the start of the
	// imported vault (a test seam: it can fail or stall that window).
	importHook func() error
	// prepareHook, if set, runs at the end of a successful Prepare (a test
	// seam: it can make the preparation fail).
	prepareHook func(next *catalog.Snapshot) error
}

// vaultSpec is what a runner serves: a catalog vault with its spaces in the
// form the index and store use.
type vaultSpec struct {
	Name, Description, Dir string
	Spaces                 []space.Space
	Info                   []api.SpaceInfo
}

// specOf converts a catalog vault.
func specOf(v catalog.Vault) vaultSpec {
	sp := vaultSpec{Name: v.Name, Description: v.Description, Dir: v.Dir}
	for _, s := range v.Spaces {
		sp.Spaces = append(sp.Spaces, space.Space{
			Name: s.Name, Prefix: s.Prefix, Git: s.Git, Write: space.WritePolicy(s.Write), Flag: s.Flag,
			Registered: s.Registered, SearchDefault: s.SearchDefault, Untrusted: s.Untrusted,
			CommitPrefix: s.CommitPrefix, RequiredFields: s.RequiredFields, StaleDays: s.StaleDays,
		})
		sp.Info = append(sp.Info, api.SpaceInfo{
			Name: s.Name, Prefix: s.Prefix, Description: s.Description, Write: string(s.Write), Flag: s.Flag,
			Git: s.Git, Search: s.SearchDefault, Untrusted: s.Untrusted,
		})
	}
	return sp
}

// runner is one served vault and its background loop.
type runner struct {
	app    *app
	vault  *vaults.Vault
	spec   vaultSpec
	cancel context.CancelFunc
	done   chan struct{}
}

func newHost(loopCtx context.Context, base *config.Config, version string, log *slog.Logger, m *metrics.Metrics) *host {
	h := &host{
		base: base, version: version, log: log, metrics: m, loopCtx: loopCtx,
		hub:     vaults.NewHub(&vaults.State{Auth: auth.NewRegistry(nil), Vaults: map[string]*vaults.Vault{}}),
		running: map[string]*runner{},
	}
	h.admins.Store(auth.NewRegistry(nil))
	h.accounts.Store(&[]catalog.AdminAccount{})
	return h
}

// build creates the vault directory if needed, initialises git and builds the
// index; the loop is not started. created says the directory did not exist.
func (h *host) build(spec vaultSpec) (r *runner, created bool, err error) {
	if _, err := os.Stat(spec.Dir); os.IsNotExist(err) {
		created = true
	}
	a, svc, err := newVault(h.loopCtx, h.base, spec, h.version, h.metrics, h.log)
	if err != nil {
		return nil, created, err
	}
	return &runner{app: a, spec: spec, vault: servedVault(spec, svc, a), done: make(chan struct{})}, created, nil
}

func servedVault(spec vaultSpec, svc service.API, a *app) *vaults.Vault {
	return &vaults.Vault{
		Name: spec.Name, Description: spec.Description, API: svc, Ready: a.ready, Spaces: spec.Info,
		HasSpace: func(n string) bool { _, ok := a.spaces.Get(n); return ok },
	}
}

// run starts a built runner's loop.
func (h *host) run(r *runner) {
	ctx, cancel := context.WithCancel(h.loopCtx)
	r.cancel = cancel
	go func() {
		defer close(r.done)
		r.app.loop(ctx)
	}()
}

// start builds a runner and starts its loop.
func (h *host) start(spec vaultSpec, _ *config.Config) (*runner, error) {
	r, _, err := h.build(spec)
	if err != nil {
		return nil, err
	}
	h.run(r)
	return r, nil
}

// halt ends a runner's loop. The data stays on disk.
func (h *host) halt(r *runner) {
	if r.cancel != nil {
		r.cancel()
		<-r.done
	}
}

// stop ends a runner's loop and forgets its metrics.
func (h *host) stop(r *runner) {
	h.halt(r)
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

// prepared is a snapshot made ready by Prepare. It holds h.mu until Commit or
// Abort.
type prepared struct {
	h        *host
	next     map[string]*runner
	built    []*runner
	created  map[*runner]bool // built runners whose directory Prepare created
	replaced []*runner        // running runners that built ones replace
	removed  []*runner        // running runners of vaults no longer in the catalog
	state    *vaults.State
	admins   *auth.Registry
	accounts []catalog.AdminAccount
}

// Prepare implements catalog.Applier. A vault whose directory and spaces are
// unchanged keeps its runner (a new description is just shown); a new vault,
// or one whose spaces changed, gets a new runner built from disk. Nothing of
// it serves until Commit.
func (h *host) Prepare(ctx context.Context, prev, next *catalog.Snapshot) (catalog.Pending, error) {
	h.mu.Lock()
	p := &prepared{h: h, next: map[string]*runner{}, created: map[*runner]bool{}}
	ok := false
	defer func() {
		if !ok {
			p.discard()
			h.mu.Unlock()
		}
	}()
	for _, v := range next.Vaults {
		spec := specOf(v)
		if r := h.running[v.Name]; r != nil && filepath.Clean(r.spec.Dir) == filepath.Clean(spec.Dir) && reflect.DeepEqual(r.spec.Spaces, spec.Spaces) {
			nr := *r
			nr.spec = spec
			nr.vault = &vaults.Vault{Name: spec.Name, Description: spec.Description, API: r.vault.API, Ready: r.vault.Ready, HasSpace: r.vault.HasSpace, Spaces: spec.Info}
			p.next[v.Name] = &nr
			continue
		}
		nr, created, err := h.build(spec)
		if err != nil {
			if created {
				p.removeCreated(spec.Dir)
			}
			return nil, err
		}
		if created {
			p.created[nr] = true
		}
		p.built = append(p.built, nr)
		if r := h.running[v.Name]; r != nil {
			p.replaced = append(p.replaced, r)
		}
		p.next[v.Name] = nr
	}
	for name, r := range h.running {
		if _, keep := p.next[name]; !keep {
			p.removed = append(p.removed, r)
		}
	}
	served := make(map[string]*vaults.Vault, len(p.next))
	for n, r := range p.next {
		served[n] = r.vault
	}
	entries := make([]auth.Entry, 0, len(next.Keys))
	for _, k := range next.Keys {
		entries = append(entries, auth.Entry{User: k.User, Key: k.Name, SHA256: k.SHA256, Vaults: k.Vaults, Expires: k.ExpiresAt, Disabled: k.UserDisabled, WriteSpaces: k.WriteSpaces})
	}
	p.state = &vaults.State{Auth: auth.NewRegistry(entries), Vaults: served}
	admins := make([]auth.Entry, 0, len(next.AdminKeys))
	for _, a := range next.AdminKeys {
		exp := a.ExpiresAt
		admins = append(admins, auth.Entry{User: "admin", Key: a.Name, SHA256: a.SHA256, Expires: &exp})
	}
	p.admins = auth.NewRegistry(admins)
	p.accounts = append([]catalog.AdminAccount(nil), next.AdminAccounts...)
	if h.prepareHook != nil {
		if err := h.prepareHook(next); err != nil {
			return nil, err
		}
	}
	ok = true
	return p, nil
}

// Commit makes the prepared snapshot live: the loops of replaced and removed
// vaults end, the new ones start, and the served state is swapped at once.
func (p *prepared) Commit() {
	h := p.h
	defer h.mu.Unlock()
	for _, r := range p.replaced {
		h.halt(r) // its replacement keeps the vault's metrics
	}
	for _, r := range p.removed {
		h.stop(r)
		h.log.Info("vault removed; its data stays on disk", "vault", r.spec.Name, "dir", r.spec.Dir)
	}
	for _, r := range p.built {
		// Writes may have landed through the old runner since the build.
		r.app.scan(h.loopCtx)
		h.run(r)
		h.log.Info("vault started", "vault", r.spec.Name, "dir", r.spec.Dir, "spaces", len(r.spec.Spaces))
	}
	h.hub.Swap(p.state)
	h.admins.Store(p.admins)
	accts := p.accounts
	h.accounts.Store(&accts)
	h.running = p.next
}

// Abort throws the prepared runners away; a directory that Prepare created
// is removed again (it holds nothing but what Prepare put there).
func (p *prepared) Abort() {
	defer p.h.mu.Unlock()
	p.discard()
}

func (p *prepared) discard() {
	for _, r := range p.built {
		if p.created[r] {
			p.removeCreated(r.spec.Dir)
		}
	}
	p.built = nil
}

func (p *prepared) removeCreated(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		p.h.log.Warn("could not remove a vault directory made for a change that did not happen", "dir", dir, "err", err.Error())
	}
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

// Control lets an embedder (tests, the admin API) act on a running server.
// Pass a *Control in Options; it is bound when the server starts.
type Control struct {
	h   *host
	cat *catalog.Catalog
}

// Reload reads the catalog now and applies it when it changed (as the
// watcher would within a second). It fails if the server is not running.
func (c *Control) Reload() error {
	if c == nil || c.cat == nil {
		return fmt.Errorf("server is not running")
	}
	_, err := c.cat.Refresh(context.Background())
	return err
}

// Catalog is the running server's catalog.
func (c *Control) Catalog() *catalog.Catalog {
	if c == nil {
		return nil
	}
	return c.cat
}

var _ catalog.Applier = (*host)(nil)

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
func recoverInterruptedImports(cfg *config.Config, vaults []catalog.Vault, log *slog.Logger) {
	if cfg.ReadOnly {
		return // a read-only server changes nothing on disk
	}
	for _, sp := range vaults {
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
