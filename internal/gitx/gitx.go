// Package gitx is a thin wrapper around the git command line. Every call runs
// `git -C <root>` with a context, a fixed environment (no pager, no prompts,
// no user/system config side effects beyond safe.directory) and returns
// trimmed stdout or an error carrying stderr.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Git runs git commands in one repository.
type Git struct {
	Root string
	Bin  string // default "git"
}

// New returns a Git for root.
func New(root string) *Git { return &Git{Root: root, Bin: "git"} }

// readOnlyCmds are subcommands that never need the index lock; running them
// with GIT_OPTIONAL_LOCKS=0 keeps them from racing with a concurrent writer.
var readOnlyCmds = map[string]bool{
	"status": true, "log": true, "show": true, "rev-parse": true,
	"diff": true, "ls-files": true, "cat-file": true,
}

// Run executes `git -C Root args...` and returns trimmed stdout.
func (g *Git) Run(ctx context.Context, args ...string) (string, error) {
	out, err := g.run(ctx, nil, nil, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// run executes git and returns raw stdout. extraEnv is appended to the
// environment; stdin may be nil.
func (g *Git) run(ctx context.Context, stdin []byte, extraEnv []string, args ...string) ([]byte, error) {
	bin := g.Bin
	if bin == "" {
		bin = "git"
	}
	full := append([]string{
		"-C", g.Root,
		"-c", "safe.directory=*",
		"-c", "core.quotepath=off",
		"-c", "core.hooksPath=/dev/null",
		"-c", "commit.gpgsign=false",
		// Defence in depth against a repository inside the vault that names a
		// program to run: a nested repository is a gitlink, and git status
		// would otherwise run git status inside it, honouring its
		// core.fsmonitor. These keep git from looking into one at all.
		"-c", "core.fsmonitor=false",
		"-c", "diff.ignoreSubmodules=all",
		"-c", "submodule.recurse=false",
	}, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "LC_ALL=C", "GIT_LITERAL_PATHSPECS=1")
	if len(args) > 0 && readOnlyCmds[args[0]] {
		env = append(env, "GIT_OPTIONAL_LOCKS=0")
	}
	cmd.Env = append(env, extraEnv...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), cerr)
		}
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// IsRepo reports whether Root is (inside) a git work tree.
func (g *Git) IsRepo(ctx context.Context) (bool, error) {
	if st, err := os.Stat(g.Root); err != nil || !st.IsDir() {
		return false, nil
	}
	out, err := g.run(ctx, nil, nil, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		if ctx.Err() != nil {
			return false, err
		}
		// "not a git repository" is a plain negative answer.
		return false, nil
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// IsRoot reports whether Root is itself the top level of a git work tree,
// as opposed to a directory inside someone else's repository.
func (g *Git) IsRoot(ctx context.Context) (bool, error) {
	if ok, err := g.IsRepo(ctx); err != nil || !ok {
		return false, err
	}
	out, err := g.run(ctx, nil, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return false, err
		}
		return false, nil
	}
	top, root := strings.TrimSpace(string(out)), g.Root
	if r, err := filepath.EvalSymlinks(top); err == nil {
		top = r
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	abs, err := filepath.Abs(root)
	if err == nil {
		root = abs
	}
	return filepath.Clean(top) == filepath.Clean(root), nil
}

// Head returns the current HEAD commit hash ("" for an unborn branch).
func (g *Git) Head(ctx context.Context) (string, error) {
	if h, ok := g.headFromFiles(); ok {
		return h, nil
	}
	out, err := g.run(ctx, nil, nil, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		// --verify --quiet exits 1 without output when HEAD does not exist.
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

var hexHash = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// headFromFiles resolves HEAD by reading .git/HEAD and the loose ref it names,
// which saves a git process per call. ok is false for anything unusual (a
// .git file, packed or reftable refs, detached HEAD, unborn branch); callers
// then ask git.
func (g *Git) headFromFiles() (string, bool) {
	gitDir := filepath.Join(g.Root, ".git")
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return "", false
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: ")
	if !ok || !strings.HasPrefix(ref, "refs/heads/") || strings.Contains(ref, "..") {
		return "", false
	}
	b, err = os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref)))
	if err != nil {
		return "", false
	}
	h := strings.TrimSpace(string(b))
	return h, hexHash.MatchString(h)
}

// StatusEntry is one line of `git status --porcelain=v1 -z`.
type StatusEntry struct {
	XY   string // two status letters, e.g. " M", "??", "D "
	Path string // slash path relative to Root
	Orig string // original path for renames
}

// Status returns modified, deleted and untracked (non-ignored) paths.
// It runs with GIT_OPTIONAL_LOCKS=0, so it never writes the index back and is
// safe to call without holding the store's write lock.
func (g *Git) Status(ctx context.Context) ([]StatusEntry, error) {
	return g.status(ctx, nil, nil)
}

// StatusLocked is Status for callers that hold the store's write lock: git may
// persist the refreshed index stat data, so later calls do not re-hash files.
// With paths, only those paths (exact, no globbing) are examined.
func (g *Git) StatusLocked(ctx context.Context, paths []string) ([]StatusEntry, error) {
	mctx, cancel, err := mutating(ctx) // it may take index.lock to write back
	if err != nil {
		return nil, err
	}
	defer cancel()
	return g.status(mctx, paths, []string{"GIT_OPTIONAL_LOCKS=1"})
}

func (g *Git) status(ctx context.Context, paths, extraEnv []string) ([]StatusEntry, error) {
	args := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}
	if paths != nil {
		if len(paths) == 0 {
			return nil, nil
		}
		args = append(args, "--")
		args = append(args, paths...)
	}
	out, err := g.run(ctx, nil, extraEnv, args...)
	if err != nil {
		return nil, err
	}
	return parseStatus(out), nil
}

// RefreshIndex runs `git update-index -q --refresh` so the index stat data
// matches the work tree (after a clone, rsync or a different git touching the
// same files). "Needs update" (exit status 1) is not an error: it only means
// some files differ from the index, which is normal. Call it under the
// store's write lock.
func (g *Git) RefreshIndex(ctx context.Context) error {
	mctx, cancel, err := mutating(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = g.run(mctx, nil, nil, "update-index", "-q", "--refresh")
	if err != nil && mctx.Err() == nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil
		}
	}
	return err
}

func parseStatus(out []byte) []StatusEntry {
	var entries []StatusEntry
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		e := StatusEntry{XY: f[:2], Path: f[3:]}
		if e.XY[0] == 'R' || e.XY[0] == 'C' || e.XY[1] == 'R' || e.XY[1] == 'C' {
			if i+1 < len(fields) {
				i++
				e.Orig = fields[i]
			}
		}
		entries = append(entries, e)
	}
	return entries
}

type keyCtx struct{}

// WithKey returns a context whose commits use "<key>@obs-srv.local" as the
// author email (the author name stays the one passed to Commit). Without it
// the email local part is derived from the author name.
func WithKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, keyCtx{}, key)
}

// Commit stages exactly the given paths (additions, modifications and
// deletions) and commits them with the given author name and message.
// The author email is "<name>@obs-srv.local". Returns the new commit hash,
// or "" if the paths contain no change. It never stages or commits anything
// outside paths.
func (g *Git) Commit(ctx context.Context, paths []string, author, message string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	// Paths go through stdin so large batches cannot exceed the argument limit.
	var spec bytes.Buffer
	for _, p := range paths {
		spec.WriteString(p)
		spec.WriteByte(0)
	}
	mctx, cancel, err := mutating(ctx)
	if err != nil {
		return "", err
	}
	defer cancel()
	if _, err := g.run(mctx, spec.Bytes(), nil, "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", err
	}
	// diff has no pathspec-from-file, so list everything staged and intersect.
	staged, err := g.run(ctx, nil, nil, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return "", err
	}
	want := make(map[string]bool, len(paths))
	for _, p := range paths {
		want[p] = true
	}
	changed := false
	for f := range strings.SplitSeq(string(staged), "\x00") {
		if want[f] {
			changed = true
			break
		}
	}
	if !changed {
		return "", nil
	}
	if err := g.commitPaths(mctx, spec.Bytes(), author, message); err != nil {
		// Do not leave our paths staged: the caller is about to restore the files.
		_, _ = g.run(context.WithoutCancel(ctx), spec.Bytes(), nil, "reset", "-q", "--pathspec-from-file=-", "--pathspec-file-nul")
		return "", err
	}
	return g.Head(ctx)
}

// CommitEmpty records an event as a commit that changes no file (git commit
// --allow-empty), with the given author name and message. It returns the new
// commit hash.
func (g *Git) CommitEmpty(ctx context.Context, author, message string) (string, error) {
	mctx, cancel, err := mutating(ctx)
	if err != nil {
		return "", err
	}
	defer cancel()
	name := sanitizeName(author)
	local := sanitizeEmailLocal(author)
	env := []string{
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + local + "@obs-srv.local",
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + local + "@obs-srv.local",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
	}
	if _, err := g.run(mctx, nil, env, "commit", "-q", "--allow-empty", "--only", "-m", message); err != nil {
		return "", err
	}
	return g.Head(ctx)
}

// CommitIndexed is Commit for paths git already knows (modified or deleted
// tracked files, not new ones): it skips the staging and the "anything
// staged?" probe, so a typical write costs one git process instead of four.
// If git does not know a path, or reports nothing to commit, it falls back to
// Commit, which handles both.
func (g *Git) CommitIndexed(ctx context.Context, paths []string, author, message string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	var spec bytes.Buffer
	for _, p := range paths {
		spec.WriteString(p)
		spec.WriteByte(0)
	}
	mctx, cancel, err := mutating(ctx)
	if err != nil {
		return "", err
	}
	defer cancel()
	if err := g.commitPaths(mctx, spec.Bytes(), author, message); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return g.Commit(ctx, paths, author, message)
	}
	return g.Head(ctx)
}

// mutatingTimeout bounds a git command that writes to the repository.
const mutatingTimeout = 60 * time.Second

// mutating returns a context for a git command that modifies the repository.
// Killing such a command when the caller's request is cancelled would leave a
// stale .git/index.lock behind and fail every later write, so once started it
// runs to completion (bounded by mutatingTimeout). A context that is already
// done is still honoured.
func mutating(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), mutatingTimeout)
	return c, cancel, nil
}

// commitPaths runs `git commit --only` for the NUL-separated pathspec.
// Auto-maintenance is switched off: git would otherwise spawn a
// `git maintenance run --auto` child after every commit; Maintain runs it on
// its own schedule instead.
func (g *Git) commitPaths(ctx context.Context, spec []byte, author, message string) error {
	name := sanitizeName(author)
	local := sanitizeEmailLocal(author)
	if key, _ := ctx.Value(keyCtx{}).(string); key != "" {
		local = sanitizeEmailLocal(key)
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + local + "@obs-srv.local",
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + local + "@obs-srv.local",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
	}
	_, err := g.run(ctx, spec, env, "commit", "-q", "-m", message, "--pathspec-from-file=-", "--pathspec-file-nul")
	return err
}

// Maintain runs `git maintenance run --auto`: it packs loose objects once git's
// own thresholds are exceeded and does nothing otherwise. Call it under the
// store's write lock, off the request path.
func (g *Git) Maintain(ctx context.Context) error {
	_, err := g.run(ctx, nil, nil, "maintenance", "run", "--auto", "--quiet")
	return err
}

func sanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '<' || r == '>' || r == '\n' || r == '\r' || r == 0 {
			return -1
		}
		return r
	}, s)
	if s = strings.TrimSpace(s); s == "" {
		return "unknown"
	}
	return s
}

func sanitizeEmailLocal(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, s)
	if strings.Trim(s, "-") == "" {
		return "unknown"
	}
	return s
}

// ShowHead returns the content of path at HEAD (ok=false if absent at HEAD).
func (g *Git) ShowHead(ctx context.Context, path string) (content []byte, ok bool, err error) {
	head, err := g.Head(ctx)
	if err != nil {
		return nil, false, err
	}
	if head == "" {
		return nil, false, nil
	}
	// cat-file -e distinguishes "absent" from real failures without parsing stderr.
	if _, err := g.run(ctx, nil, nil, "cat-file", "-e", "HEAD:"+path); err != nil {
		if ctx.Err() != nil {
			return nil, false, err
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out, err := g.run(ctx, nil, nil, "show", "HEAD:"+path)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// LogEntry is one commit from Log.
type LogEntry struct {
	Hash    string
	Author  string
	Email   string // author email; the local part is the key name
	Time    time.Time
	Subject string
}

// KeyOf returns the key name recorded in an author email ("<key>@obs-srv.local"),
// or "" for any other address.
func KeyOf(email string) string {
	local, ok := strings.CutSuffix(email, "@obs-srv.local")
	if !ok {
		return ""
	}
	return local
}

// Log returns commits since `since`, optionally filtered by exact author name.
func (g *Git) Log(ctx context.Context, since time.Time, author string) ([]LogEntry, error) {
	head, err := g.Head(ctx)
	if err != nil {
		return nil, err
	}
	if head == "" {
		return nil, nil
	}
	args := []string{"log", "--since=" + since.Format(time.RFC3339), "--format=%H%x1f%an%x1f%aI%x1f%s%x1f%ae"}
	if author != "" {
		args = append(args, "--extended-regexp", "--author=^"+regexp.QuoteMeta(author)+" <")
	}
	out, err := g.run(ctx, nil, nil, args...)
	if err != nil {
		return nil, err
	}
	var entries []LogEntry
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\x1f", 5)
		if len(parts) != 5 {
			continue
		}
		t, err := time.Parse(time.RFC3339, parts[2])
		if err != nil {
			return nil, fmt.Errorf("git log: bad date %q: %w", parts[2], err)
		}
		entries = append(entries, LogEntry{Hash: parts[0], Author: parts[1], Email: parts[4], Time: t, Subject: parts[3]})
	}
	return entries, nil
}
