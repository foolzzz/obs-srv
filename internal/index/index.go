// Package index keeps an in-memory, immutable snapshot of the vault: files,
// parsed notes and the resolved link graph. Snapshots are rebuilt on change
// and swapped atomically; readers never lock.
package index

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/zone"
)

// File is any non-hidden file in the vault.
type File struct {
	Path    string // slash-separated, relative to the vault root, exact case
	Zone    string
	Size    int64
	ModTime time.Time
	SHA256  string // hex; computed for every file
}

// Note is a parsed markdown file.
type Note struct {
	File
	ofm.Parsed
	Title   string // file name without ".md"
	Content string // full file text
	Lower   string // strings.ToLower(Content), for search
}

// ResolutionKind values mirror api.*Kind constants.
type ResolutionKind string

const (
	Resolved   ResolutionKind = "resolved"
	Unresolved ResolutionKind = "unresolved"
	Ambiguous  ResolutionKind = "ambiguous"
	ViaAlias   ResolutionKind = "alias"
	Self       ResolutionKind = "self"
)

// Resolution is the outcome of resolving one link target.
type Resolution struct {
	Kind       ResolutionKind
	Path       string   // set when Kind is Resolved, ViaAlias or Self
	Candidates []string // set when Kind is Ambiguous (sorted)
}

// ResolvedLink is a link with its source note and resolution.
type ResolvedLink struct {
	ofm.Link
	Source     string
	Resolution Resolution
}

// Snapshot is an immutable view of the vault. Build fills every field;
// tests may construct one directly.
type Snapshot struct {
	Files   map[string]*File          // exact path -> file (notes included)
	Notes   map[string]*Note          // exact path -> markdown note
	Out     map[string][]ResolvedLink // source path -> its links, same order as Note.Links
	In      map[string][]ResolvedLink // target path -> links resolving to it (Resolved, ViaAlias)
	Lower   map[string]string         // lowercase path -> exact path
	BuiltAt time.Time
}

// Build resolves every link and returns a complete snapshot.
func Build(files []*File, notes []*Note, builtAt time.Time) *Snapshot {
	panic("index.Build: not implemented")
}

// Lookup finds a file by path, case-insensitively, returning its exact path.
func (s *Snapshot) Lookup(path string) (string, bool) {
	panic("Snapshot.Lookup: not implemented")
}

// Resolve resolves a link target (no fragment, no alias) as written in note
// `from` ("" = vault root).
func (s *Snapshot) Resolve(target, from string) Resolution {
	panic("Snapshot.Resolve: not implemented")
}

// Index owns the current snapshot and refreshes it from disk.
type Index struct {
	root  string
	zones *zone.Set
	cur   atomic.Pointer[Snapshot]
}

// New creates an index over root. Call Rebuild before serving.
func New(root string, zones *zone.Set) *Index {
	return &Index{root: root, zones: zones}
}

// Current returns the latest snapshot (nil before the first Rebuild).
func (ix *Index) Current() *Snapshot { return ix.cur.Load() }

// Rebuild reads every non-hidden file under root and swaps in a new snapshot.
func (ix *Index) Rebuild(ctx context.Context) error {
	panic("Index.Rebuild: not implemented")
}

// Scan stats every file, reparses those whose size or mtime changed, picks up
// additions and deletions, and swaps in a new snapshot if anything changed.
// It returns the changed paths (added, modified or removed).
func (ix *Index) Scan(ctx context.Context) ([]string, error) {
	panic("Index.Scan: not implemented")
}
