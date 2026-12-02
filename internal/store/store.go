// Package store is the only component that writes to the vault. It applies a
// batch of operations atomically (all or nothing), checks content hashes,
// writes files atomically, commits git-tracked changes with the caller as
// author, and commits out-of-band ("external") edits after a quiet period.
//
// Space write policies are enforced by the service layer before Apply is
// called; the store only uses spaces to decide git tracking, commit prefixes
// and to never touch WriteDeny spaces when rewriting links.
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
)

const defaultMaxFileBytes = 4 << 20

// Options tunes the store.
type Options struct {
	ExternalAuthor string // author of external-change commits, e.g. "external"
	MaxFileBytes   int    // reject writes producing larger files; default 4 MiB
	// Phase, if set, receives the duration of each phase of a write
	// (lock_wait, external_precommit, write_files, git_commit, index_refresh).
	Phase func(phase string, d time.Duration)
}

// Store applies writes. It is safe for concurrent use: writes are serialized
// by an in-process mutex plus an flock on <root>/.git/obs-srv.lock.
type Store struct {
	root   string
	spaces *space.Set
	git    *gitx.Git
	snap   func() *index.Snapshot
	opts   Options

	mu   sync.Mutex
	seen map[string]time.Time // dirty path -> first time CommitExternal saw it
	// clean remembers the file stat of paths this store committed itself, so a
	// later Apply can tell "untouched since our commit" without asking git.
	// Guarded by the write lock.
	clean       map[string]fileStat
	lastRefresh time.Time // last index refresh (write lock)
	// pending mirrors len(seen) so callers can poll it without the write lock.
	pending atomic.Int64
}

// New creates a store. snap returns the current index snapshot (used for
// backlinks when moving files and for case-insensitive path lookup).
func New(root string, spaces *space.Set, git *gitx.Git, snap func() *index.Snapshot, opts Options) *Store {
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = defaultMaxFileBytes
	}
	if opts.ExternalAuthor == "" {
		opts.ExternalAuthor = "external"
	}
	return &Store{root: root, spaces: spaces, git: git, snap: snap, opts: opts, seen: map[string]time.Time{}, clean: map[string]fileStat{}}
}

func (s *Store) snapshot() *index.Snapshot {
	if s.snap != nil {
		if sn := s.snap(); sn != nil {
			return sn
		}
	}
	return &index.Snapshot{}
}

func (s *Store) abs(rel string) string { return filepath.Join(s.root, filepath.FromSlash(rel)) }

// Init prepares root: creates it if missing; `git init` if it is not a repo
// (committing any existing tracked-space files as "obs-srv: initial import");
// never rewrites an existing repo.
func (s *Store) Init(ctx context.Context) error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return fmt.Errorf("create vault root: %w", err)
	}
	// A directory inside another repository (a vault inside a legacy single-vault repo) is
	// not a repo of its own: git would put every write in the outer one.
	ok, err := s.git.IsRoot(ctx)
	if err != nil {
		return err
	}
	if ok {
		s.refreshIndex(ctx)
		return nil
	}
	if _, err := s.git.Run(ctx, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	// A fresh repository gets a .gitignore for untracked spaces and editor or
	// OS state, unless the directory already has one.
	if _, err := os.Lstat(s.abs(".gitignore")); errors.Is(err, fs.ErrNotExist) {
		ignore := []string{".DS_Store", ".trash/", ".obsidian/workspace*.json"}
		for _, z := range s.spaces.All() {
			if !z.Git && z.Prefix != "" {
				ignore = append(ignore, "/"+z.Prefix)
			}
		}
		if err := os.WriteFile(s.abs(".gitignore"), []byte(strings.Join(ignore, "\n")+"\n"), 0o644); err != nil {
			return fmt.Errorf("write .gitignore: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("stat .gitignore: %w", err)
	}
	// Import exactly what git would report as untracked (it honours
	// .gitignore and includes hidden directories such as .obsidian/), limited
	// to git-tracked spaces. This is the same view CommitExternal uses, so the
	// first scan does not find leftovers to commit as external changes.
	entries, err := s.git.StatusLocked(ctx, nil)
	if err != nil {
		return fmt.Errorf("scan vault for initial import: %w", err)
	}
	var paths []string
	for _, e := range entries {
		if s.spaces.Of(e.Path).Git {
			paths = append(paths, e.Path)
		}
	}
	sort.Strings(paths)
	if _, err := s.git.Commit(ctx, paths, "obs-srv", "obs-srv: initial import"); err != nil {
		return err
	}
	s.refreshIndex(ctx)
	return nil
}

// refreshIndex brings the git index stat data in line with the work tree so
// later status calls do not re-hash every file. Callers hold the write lock
// (or are in Init, before serving). A failure only costs speed and never
// invalidates a commit that already happened, so it is logged, not returned.
func (s *Store) refreshIndex(ctx context.Context) {
	s.lastRefresh = time.Now()
	if err := s.git.RefreshIndex(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("git index refresh failed", "err", err.Error())
	}
}

// Pending returns how many dirty paths CommitExternal has seen but not yet
// committed (still inside their quiet period). It does not take the write lock.
func (s *Store) Pending() int { return int(s.pending.Load()) }

func (s *Store) phase(name string, since time.Time) time.Duration {
	d := time.Since(since)
	if s.opts.Phase != nil {
		s.opts.Phase(name, d)
	}
	return d
}

// lock takes the in-process mutex and the cross-process file lock. The
// returned function releases both.
func (s *Store) lock(ctx context.Context) (func(), error) {
	s.mu.Lock()
	f, err := os.OpenFile(filepath.Join(s.root, ".git", "obs-srv.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("open write lock: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			_ = f.Close()
			s.mu.Unlock()
			return nil, fmt.Errorf("flock: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			s.mu.Unlock()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		s.mu.Unlock()
	}, nil
}

// dirtyTracked returns the git-tracked-space paths that are dirty in the work
// tree (renames contribute both names). With a non-nil paths only those paths
// are examined. The caller holds the write lock, so git may refresh the index.
func (s *Store) dirtyTracked(ctx context.Context, paths []string) ([]string, error) {
	entries, err := s.git.StatusLocked(ctx, paths)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] && s.spaces.Of(p).Git {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, e := range entries {
		add(e.Path)
		add(e.Orig)
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) commitExternal(ctx context.Context, paths []string, subject string) (string, error) {
	var b strings.Builder
	b.WriteString(subject + "\n\n")
	for _, p := range paths {
		b.WriteString("- " + p + "\n")
	}
	h, err := s.git.Commit(ctx, paths, s.opts.ExternalAuthor, strings.TrimRight(b.String(), "\n"))
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		delete(s.seen, p)
	}
	s.pending.Store(int64(len(s.seen)))
	return h, nil
}

// CommitExternal commits git-tracked paths that are dirty in the work tree
// and whose files have not changed for at least quiet (as of now). It takes
// the write lock, so it never races with Apply. Returns the commit hash (""
// if nothing was committed) and the committed paths.
func (s *Store) CommitExternal(ctx context.Context, quiet time.Duration, now time.Time) (string, []string, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return "", nil, err
	}
	defer unlock()

	dirty, err := s.dirtyTracked(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	isDirty := make(map[string]bool, len(dirty))
	var eligible []string
	for _, p := range dirty {
		isDirty[p] = true
		first, ok := s.seen[p]
		if !ok {
			first = now
			s.seen[p] = now
		}
		if now.Sub(first) < quiet {
			continue
		}
		st, err := os.Lstat(s.abs(p))
		switch {
		case err == nil:
			if st.ModTime().After(now.Add(-quiet)) {
				continue
			}
		case os.IsNotExist(err):
		default:
			return "", nil, err
		}
		eligible = append(eligible, p)
	}
	for p := range s.seen {
		if !isDirty[p] {
			delete(s.seen, p)
		}
	}
	s.pending.Store(int64(len(s.seen)))
	if len(eligible) == 0 {
		return "", nil, nil
	}
	h, err := s.commitExternal(ctx, eligible, "external: out-of-band changes")
	if err != nil {
		return "", nil, err
	}
	if h == "" {
		return "", nil, nil
	}
	s.refreshIndex(ctx)
	return h, eligible, nil
}

// indexRefreshEvery bounds how stale the git index stat data may get between
// refreshes triggered by Apply. Our own commits keep the entries they touch
// fresh, so only out-of-band file touches need this safety net.
const indexRefreshEvery = 30 * time.Second

// cleanCacheMax bounds the stat cache; it is reset when exceeded.
const cleanCacheMax = 8192

// fileStat identifies a file version cheaply. ctime is included so that an
// edit that restores the old mtime is still noticed.
type fileStat struct {
	size  int64
	mtime int64
	ctime int64
	ino   uint64
}

func statOf(fi fs.FileInfo) (fileStat, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStat{}, false
	}
	return fileStat{size: fi.Size(), mtime: fi.ModTime().UnixNano(), ctime: ctimeNano(st), ino: st.Ino}, true
}

// knownClean reports whether rel is unchanged since this store committed it.
func (s *Store) knownClean(rel string) bool {
	want, ok := s.clean[rel]
	if !ok {
		return false
	}
	fi, err := os.Lstat(s.abs(rel))
	if err != nil {
		return false
	}
	got, ok := statOf(fi)
	return ok && got == want
}

// markClean records the current stat of the paths just committed.
func (s *Store) markClean(paths []string) {
	if len(s.clean)+len(paths) > cleanCacheMax {
		s.clean = map[string]fileStat{}
	}
	for _, p := range paths {
		delete(s.clean, p)
		fi, err := os.Lstat(s.abs(p))
		if err != nil {
			continue
		}
		if st, ok := statOf(fi); ok {
			s.clean[p] = st
		}
	}
}

// WithWriteLock runs fn while the store's write lock (in-process and across
// processes) is held, so no API write or external-change commit runs
// meanwhile. Use it for a consistent snapshot of the directory.
func (s *Store) WithWriteLock(ctx context.Context, fn func() error) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// Maintain lets git pack loose objects when its thresholds say so. Commits
// run with git's own auto-maintenance disabled, so the background loop calls
// this occasionally.
func (s *Store) Maintain(ctx context.Context) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.git.Maintain(ctx)
}
