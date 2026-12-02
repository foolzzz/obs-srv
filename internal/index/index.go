// Package index keeps an in-memory, immutable snapshot of the vault: files,
// parsed notes and the resolved link graph. Snapshots are rebuilt on change
// and swapped atomically; readers never lock.
package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/internal/vault"
)

// File is any non-hidden file in the vault.
type File struct {
	Path    string // slash-separated, relative to the vault root, exact case
	Space   string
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
	Path       string   // set when Kind is Resolved, ViaAlias or Self (the tie-break winner when Candidates has several)
	Candidates []string // all matches (sorted) when several files matched or Kind is Ambiguous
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

	// Lookup tables derived from Files and Notes, built once on first use so
	// snapshots constructed by hand work too.
	lookupOnce sync.Once
	byBase     map[string][]string // lowercase base name -> exact paths
	byAlias    map[string][]string // lowercase alias -> exact note paths
	lower      map[string]string   // Lower, or derived from Files when Lower is nil
}

func (s *Snapshot) prepare() {
	s.lookupOnce.Do(func() {
		s.lower = s.Lower
		if s.lower == nil {
			s.lower = make(map[string]string, len(s.Files))
			for p := range s.Files {
				s.lower[strings.ToLower(p)] = p
			}
		}
		s.byBase = make(map[string][]string, len(s.Files))
		for p := range s.Files {
			b := strings.ToLower(path.Base(p))
			s.byBase[b] = append(s.byBase[b], p)
		}
		s.byAlias = make(map[string][]string)
		for p, n := range s.Notes {
			seen := map[string]bool{}
			for _, a := range n.Aliases {
				k := strings.ToLower(strings.TrimSpace(a))
				if k != "" && !seen[k] {
					seen[k] = true
					s.byAlias[k] = append(s.byAlias[k], p)
				}
			}
		}
	})
}

// Build resolves every link and returns a complete snapshot.
func Build(files []*File, notes []*Note, builtAt time.Time) *Snapshot {
	s := &Snapshot{
		Files:   make(map[string]*File, len(files)),
		Notes:   make(map[string]*Note, len(notes)),
		Out:     make(map[string][]ResolvedLink, len(notes)),
		In:      make(map[string][]ResolvedLink),
		Lower:   make(map[string]string, len(files)),
		BuiltAt: builtAt,
	}
	for _, f := range files {
		s.Files[f.Path] = f
		s.Lower[strings.ToLower(f.Path)] = f.Path
	}
	for _, n := range notes {
		s.Notes[n.Path] = n
	}
	s.prepare()

	// Iterate in path order so In lists are deterministic.
	paths := make([]string, 0, len(s.Notes))
	for p := range s.Notes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		n := s.Notes[p]
		out := make([]ResolvedLink, len(n.Links))
		for i, l := range n.Links {
			rl := ResolvedLink{Link: l, Source: p, Resolution: s.Resolve(l.Target, p)}
			out[i] = rl
			if k := rl.Resolution.Kind; k == Resolved || k == ViaAlias {
				s.In[rl.Resolution.Path] = append(s.In[rl.Resolution.Path], rl)
			}
		}
		s.Out[p] = out
	}
	return s
}

// Lookup finds a file by path, case-insensitively, returning its exact path.
func (s *Snapshot) Lookup(path string) (string, bool) {
	s.prepare()
	p, ok := s.lower[strings.ToLower(path)]
	return p, ok
}

// pickCandidates decides what several matching files mean, following
// Obsidian's observed choice: a candidate in the same folder as the source
// note wins; otherwise the one closest to the vault root (fewest path
// segments); remaining ties go to the shorter path string, then lexicographic
// order. With several candidates the result is Resolved with Path set and
// Candidates listing all of them (sorted), so callers can see a tie-break.
func pickCandidates(cands []string, from string) Resolution {
	switch len(cands) {
	case 0:
		return Resolution{Kind: Unresolved}
	case 1:
		return Resolution{Kind: Resolved, Path: cands[0]}
	}
	sorted := append([]string(nil), cands...)
	sort.Strings(sorted)
	fromDir := path.Dir(from)
	rank := func(p string) (int, int, int) {
		other := 1
		if path.Dir(p) == fromDir {
			other = 0
		}
		return other, strings.Count(p, "/"), len(p)
	}
	best := sorted[0]
	bo, bs, bl := rank(best)
	for _, p := range sorted[1:] { // sorted, so equal ranks keep the lexicographically first
		o, sg, l := rank(p)
		if o != bo {
			if o < bo {
				best, bo, bs, bl = p, o, sg, l
			}
			continue
		}
		if sg < bs || (sg == bs && l < bl) {
			best, bo, bs, bl = p, o, sg, l
		}
	}
	return Resolution{Kind: Resolved, Path: best, Candidates: sorted}
}

// Resolve resolves a link target (no fragment, no alias) as written in note
// `from` ("" = vault root).
func (s *Snapshot) Resolve(target, from string) Resolution {
	s.prepare()
	if target == "" {
		return Resolution{Kind: Self, Path: from}
	}
	rootOnly := false
	if strings.HasPrefix(target, "/") {
		target = strings.TrimLeft(target, "/")
		rootOnly = true
		if target == "" {
			return Resolution{Kind: Unresolved}
		}
	}

	// A name that does not end in ".md" is tried as a note first, then as is.
	forms := []string{target}
	if !strings.EqualFold(path.Ext(target), ".md") {
		forms = []string{target + ".md", target}
	}
	for _, f := range forms {
		if cands := s.find(f, from, rootOnly); len(cands) > 0 {
			return pickCandidates(cands, from)
		}
	}

	if notes := s.byAlias[strings.ToLower(target)]; len(notes) > 0 {
		if len(notes) == 1 {
			return Resolution{Kind: ViaAlias, Path: notes[0]}
		}
		sorted := append([]string(nil), notes...)
		sort.Strings(sorted)
		return Resolution{Kind: Ambiguous, Candidates: sorted}
	}
	return Resolution{Kind: Unresolved}
}

// find returns the files named by one candidate form: path-like names try
// exact path, source-relative path, then path suffix; bare names match on the
// file name. The first level with any hit wins.
func (s *Snapshot) find(name, from string, rootOnly bool) []string {
	lname := strings.ToLower(name)
	if rootOnly || strings.Contains(name, "/") {
		if p, ok := s.lower[lname]; ok {
			return []string{p}
		}
		if rootOnly {
			return nil
		}
	} else {
		return s.byBase[lname]
	}
	if rel := path.Join(path.Dir(from), name); !strings.HasPrefix(rel, "../") && rel != ".." {
		if p, ok := s.lower[strings.ToLower(rel)]; ok {
			return []string{p}
		}
	}
	var out []string
	suffix := "/" + lname
	for _, p := range s.byBase[path.Base(lname)] {
		if strings.HasSuffix(strings.ToLower(p), suffix) {
			out = append(out, p)
		}
	}
	return out
}

type cacheEntry struct {
	size  int64
	mtime time.Time
	file  *File
	note  *Note // nil for non-markdown files
}

// Index owns the current snapshot and refreshes it from disk.
type Index struct {
	root   string
	spaces *space.Set
	cur    atomic.Pointer[Snapshot]

	mu    sync.Mutex // serializes Rebuild and Scan, guards cache
	cache map[string]*cacheEntry
}

// New creates an index over root. Call Rebuild before serving.
func New(root string, spaces *space.Set) *Index {
	return &Index{root: root, spaces: spaces}
}

// Current returns the latest snapshot (nil before the first Rebuild).
func (ix *Index) Current() *Snapshot { return ix.cur.Load() }

// Rebuild reads every non-hidden file under root and swaps in a new snapshot.
func (ix *Index) Rebuild(ctx context.Context) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.refresh(ctx, false)
	return err
}

// Scan stats every file, reparses those whose size or mtime changed, picks up
// additions and deletions, and swaps in a new snapshot if anything changed.
// It returns the changed paths (added, modified or removed).
func (ix *Index) Scan(ctx context.Context) ([]string, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.refresh(ctx, true)
}

// Refresh re-reads exactly the given vault paths (slash-separated, relative)
// and swaps in a new snapshot if any of them differ from the cache: files
// that no longer exist (or are not regular files) are dropped, the others are
// re-read, whatever their size and mtime. No directory walk happens, and the
// scan cache is updated the same way Scan would, so a later Scan reports no
// spurious changes. Hidden paths are ignored. It returns the changed paths.
// Before the first Rebuild it falls back to a full scan.
func (ix *Index) Refresh(ctx context.Context, paths []string) ([]string, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.cache == nil || ix.cur.Load() == nil {
		return ix.refresh(ctx, true)
	}
	zs := ix.spaces
	if zs == nil {
		var err error
		if zs, err = space.NewSet(nil); err != nil {
			return nil, err
		}
	}
	root, err := filepath.EvalSymlinks(ix.root)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(paths))
	var todo []pending
	var gone []string
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !fs.ValidPath(rel) || rel == "." || seen[rel] || vault.IsHidden(rel) {
			continue
		}
		seen[rel] = true
		abs := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(abs)
		switch {
		case err == nil && info.Mode().IsRegular():
			todo = append(todo, pending{abs, rel, info})
		case err == nil, errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			gone = append(gone, rel) // directory, symlink, or vanished
		default:
			return nil, fmt.Errorf("index %s: %w", rel, err)
		}
	}
	loaded, err := ix.loadAll(ctx, todo, zs)
	if err != nil {
		return nil, err
	}
	next := make(map[string]*cacheEntry, len(ix.cache)+len(loaded))
	for p, e := range ix.cache {
		next[p] = e
	}
	var changed []string
	for _, l := range loaded {
		if l.entry == nil { // vanished since the stat
			gone = append(gone, l.rel)
			continue
		}
		old := next[l.rel]
		next[l.rel] = l.entry
		if old == nil || old.file.SHA256 != l.entry.file.SHA256 || old.size != l.entry.size || !old.mtime.Equal(l.entry.mtime) {
			changed = append(changed, l.rel)
		}
	}
	for _, p := range gone {
		if _, ok := next[p]; ok {
			delete(next, p)
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	sort.Strings(changed)
	ix.cache = next
	ix.cur.Store(buildFrom(next))
	return changed, nil
}

func buildFrom(entries map[string]*cacheEntry) *Snapshot {
	files := make([]*File, 0, len(entries))
	var notes []*Note
	for _, e := range entries {
		files = append(files, e.file)
		if e.note != nil {
			notes = append(notes, e.note)
		}
	}
	return Build(files, notes, time.Now())
}

// refresh walks the vault and builds a snapshot. With reuse, entries whose
// size and mtime are unchanged are taken from the cache, and the snapshot is
// only swapped when something changed (or none exists yet).
func (ix *Index) refresh(ctx context.Context, reuse bool) ([]string, error) {
	zs := ix.spaces
	if zs == nil {
		var err error
		if zs, err = space.NewSet(nil); err != nil {
			return nil, err
		}
	}
	prev := ix.cache
	if !reuse {
		prev = nil
	}
	next := make(map[string]*cacheEntry, len(prev))
	var changed []string
	var todo []pending // files to (re)read, loaded in parallel after the walk

	// The root itself may be a symlink (e.g. a mounted volume); WalkDir would
	// not descend into it.
	root, err := filepath.EvalSymlinks(ix.root)
	if err != nil {
		return nil, err
	}
	err = filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && abs != root {
				return nil // vanished while walking
			}
			return err
		}
		if abs == root {
			return nil
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if vault.IsHidden(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() { // symlinks, sockets, devices
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if old, ok := prev[rel]; ok && old.size == info.Size() && old.mtime.Equal(info.ModTime()) {
			next[rel] = old
			return nil
		}
		todo = append(todo, pending{abs, rel, info})
		return nil
	})
	if err != nil {
		return nil, err
	}
	loaded, err := ix.loadAll(ctx, todo, zs)
	if err != nil {
		return nil, err
	}
	for _, l := range loaded {
		if l.entry == nil { // vanished since the walk
			continue
		}
		next[l.rel] = l.entry
		changed = append(changed, l.rel)
	}
	for p := range prev {
		if _, ok := next[p]; !ok {
			changed = append(changed, p)
		}
	}
	sort.Strings(changed)

	if reuse && len(changed) == 0 && ix.cur.Load() != nil {
		return nil, nil
	}
	ix.cache = next
	ix.cur.Store(buildFrom(next))
	return changed, nil
}

type pending struct {
	abs, rel string
	info     fs.FileInfo
}

type loadResult struct {
	rel   string
	entry *cacheEntry
}

// loadAll reads and parses files concurrently; opening files dominates cold
// builds, so a small worker pool pays off. A file that disappears is skipped.
func (ix *Index) loadAll(ctx context.Context, todo []pending, zs *space.Set) ([]loadResult, error) {
	out := make([]loadResult, len(todo))
	workers := min(runtime.GOMAXPROCS(0), 8, max(len(todo), 1))
	var (
		wg       sync.WaitGroup
		next     atomic.Int64
		errOnce  sync.Once
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(todo) || ctx.Err() != nil {
					return
				}
				t := todo[i]
				e, err := ix.load(t.abs, t.rel, t.info, zs)
				switch {
				case err == nil:
					out[i] = loadResult{t.rel, e}
				case errors.Is(err, fs.ErrNotExist):
				default:
					errOnce.Do(func() { firstErr = fmt.Errorf("index %s: %w", t.rel, err) })
					return
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, firstErr
}

func (ix *Index) load(abs, rel string, info fs.FileInfo, zs *space.Set) (*cacheEntry, error) {
	f := &File{Path: rel, Space: zs.Of(rel).Name, Size: info.Size(), ModTime: info.ModTime()}
	e := &cacheEntry{size: info.Size(), mtime: info.ModTime(), file: f}
	h := sha256.New()
	if vault.IsMarkdown(rel) {
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		h.Write(data)
		f.SHA256 = hex.EncodeToString(h.Sum(nil))
		f.Size = int64(len(data))
		content := string(data)
		e.note = &Note{
			File:    *f,
			Parsed:  ofm.Parse(data),
			Title:   strings.TrimSuffix(path.Base(rel), path.Ext(rel)),
			Content: content,
			Lower:   strings.ToLower(content),
		}
		return e, nil
	}
	fh, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	if _, err := io.Copy(h, fh); err != nil {
		return nil, err
	}
	f.SHA256 = hex.EncodeToString(h.Sum(nil))
	return e, nil
}
