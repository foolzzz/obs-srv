// Package gitx is a thin wrapper around the git command line. Every call runs
// `git -C <root>` with a context, a fixed environment (no pager, no prompts,
// no user/system config side effects beyond safe.directory) and returns
// trimmed stdout or an error carrying stderr.
package gitx

import (
	"context"
	"time"
)

// Git runs git commands in one repository.
type Git struct {
	Root string
	Bin  string // default "git"
}

// New returns a Git for root.
func New(root string) *Git { return &Git{Root: root, Bin: "git"} }

// Run executes `git -C Root args...` and returns stdout.
func (g *Git) Run(ctx context.Context, args ...string) (string, error) {
	panic("gitx.Run: not implemented")
}

// IsRepo reports whether Root is (inside) a git work tree.
func (g *Git) IsRepo(ctx context.Context) (bool, error) {
	panic("gitx.IsRepo: not implemented")
}

// Head returns the current HEAD commit hash ("" for an unborn branch).
func (g *Git) Head(ctx context.Context) (string, error) {
	panic("gitx.Head: not implemented")
}

// StatusEntry is one line of `git status --porcelain=v1 -z`.
type StatusEntry struct {
	XY   string // two status letters, e.g. " M", "??", "D "
	Path string // slash path relative to Root
	Orig string // original path for renames
}

// Status returns modified, deleted and untracked (non-ignored) paths.
func (g *Git) Status(ctx context.Context) ([]StatusEntry, error) {
	panic("gitx.Status: not implemented")
}

// Commit stages exactly the given paths (additions, modifications and
// deletions) and commits them with the given author name and message.
// The author email is "<name>@obs-srv.local". Returns the new commit hash.
// It never stages anything outside paths.
func (g *Git) Commit(ctx context.Context, paths []string, author, message string) (string, error) {
	panic("gitx.Commit: not implemented")
}

// ShowHead returns the content of path at HEAD (ok=false if absent at HEAD).
func (g *Git) ShowHead(ctx context.Context, path string) (content []byte, ok bool, err error) {
	panic("gitx.ShowHead: not implemented")
}

// LogEntry is one commit from Log.
type LogEntry struct {
	Hash    string
	Author  string
	Time    time.Time
	Subject string
}

// Log returns commits since `since`, optionally filtered by author name.
func (g *Git) Log(ctx context.Context, since time.Time, author string) ([]LogEntry, error) {
	panic("gitx.Log: not implemented")
}
