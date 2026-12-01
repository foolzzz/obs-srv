// Package store is the only component that writes to the vault. It applies a
// batch of operations atomically (all or nothing), checks content hashes,
// writes files atomically, commits git-tracked changes with the caller as
// author, and commits out-of-band ("external") edits after a quiet period.
//
// Zone write policies are enforced by the service layer before Apply is
// called; the store only uses zones to decide git tracking, commit prefixes
// and to never touch WriteDeny zones when rewriting links.
package store

import (
	"context"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/zone"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Options tunes the store.
type Options struct {
	ExternalAuthor string // author of external-change commits, e.g. "external"
	MaxFileBytes   int    // reject writes producing larger files; default 4 MiB
}

// Store applies writes. It is safe for concurrent use: writes are serialized
// by an in-process mutex plus an flock on <root>/.git/obs-srv.lock.
type Store struct {
	root  string
	zones *zone.Set
	git   *gitx.Git
	snap  func() *index.Snapshot
	opts  Options
}

// New creates a store. snap returns the current index snapshot (used for
// backlinks when moving files and for case-insensitive path lookup).
func New(root string, zones *zone.Set, git *gitx.Git, snap func() *index.Snapshot, opts Options) *Store {
	return &Store{root: root, zones: zones, git: git, snap: snap, opts: opts}
}

// Init prepares root: creates it if missing; `git init` if it is not a repo
// (committing any existing tracked-zone files as "obs-srv: initial import");
// never rewrites an existing repo.
func (s *Store) Init(ctx context.Context) error {
	panic("Store.Init: not implemented")
}

// Apply validates and applies req as one unit for caller. It returns the new
// commit (if any git-tracked file changed) and per-op results.
func (s *Store) Apply(ctx context.Context, caller string, req api.ApplyRequest) (api.ApplyResponse, error) {
	panic("Store.Apply: not implemented")
}

// CommitExternal commits git-tracked paths that are dirty in the work tree
// and whose files have not changed for at least quiet (as of now). It takes
// the write lock, so it never races with Apply. Returns the commit hash (""
// if nothing was committed) and the committed paths.
func (s *Store) CommitExternal(ctx context.Context, quiet time.Duration, now time.Time) (string, []string, error) {
	panic("Store.CommitExternal: not implemented")
}
