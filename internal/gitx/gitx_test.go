package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRepo(t *testing.T) *Git {
	t.Helper()
	dir := t.TempDir()
	g := New(dir)
	if _, err := g.Run(context.Background(), "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	return g
}

func write(t *testing.T, g *Git, rel, content string) {
	t.Helper()
	p := filepath.Join(g.Root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestIsRepo(t *testing.T) {
	ctx := context.Background()
	if ok, err := New(t.TempDir()).IsRepo(ctx); err != nil || ok {
		t.Fatalf("plain dir: ok=%v err=%v", ok, err)
	}
	if ok, err := New(filepath.Join(t.TempDir(), "missing")).IsRepo(ctx); err != nil || ok {
		t.Fatalf("missing dir: ok=%v err=%v", ok, err)
	}
	if ok, err := newRepo(t).IsRepo(ctx); err != nil || !ok {
		t.Fatalf("repo: ok=%v err=%v", ok, err)
	}
}

func TestHeadUnbornAndAfterCommit(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	if h, err := g.Head(ctx); err != nil || h != "" {
		t.Fatalf("unborn head = %q, %v", h, err)
	}
	write(t, g, "a.md", "one\n")
	h, err := g.Commit(ctx, []string{"a.md"}, "alice", "first")
	if err != nil || len(h) != 40 {
		t.Fatalf("commit = %q, %v", h, err)
	}
	if got, _ := g.Head(ctx); got != h {
		t.Fatalf("head %q != commit %q", got, h)
	}
}

func TestCommitOnlyGivenPaths(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	write(t, g, "b.md", "b\n")
	if _, err := g.Commit(ctx, []string{"a.md", "b.md"}, "alice", "base"); err != nil {
		t.Fatal(err)
	}
	write(t, g, "a.md", "a2\n")
	write(t, g, "b.md", "b2\n")
	write(t, g, "c.md", "c\n")
	// Stage an unrelated file by hand: it must stay out of the commit.
	if _, err := g.Run(ctx, "add", "c.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Commit(ctx, []string{"a.md"}, "alice", "only a"); err != nil {
		t.Fatal(err)
	}
	st, err := g.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range st {
		got[e.Path] = e.XY
	}
	if len(got) != 2 || got["b.md"] != " M" || got["c.md"] != "A " {
		t.Fatalf("status after partial commit = %v", got)
	}
	files, _ := g.Run(ctx, "show", "--name-only", "--format=", "HEAD")
	if files != "a.md" {
		t.Fatalf("commit contains %q", files)
	}
}

func TestCommitDeletionAndNoChange(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	if _, err := g.Commit(ctx, []string{"a.md"}, "alice", "base"); err != nil {
		t.Fatal(err)
	}
	if h, err := g.Commit(ctx, []string{"a.md"}, "alice", "noop"); err != nil || h != "" {
		t.Fatalf("no-change commit = %q, %v", h, err)
	}
	if h, err := g.Commit(ctx, nil, "alice", "empty"); err != nil || h != "" {
		t.Fatalf("empty paths commit = %q, %v", h, err)
	}
	if err := os.Remove(filepath.Join(g.Root, "a.md")); err != nil {
		t.Fatal(err)
	}
	h, err := g.Commit(ctx, []string{"a.md"}, "alice", "delete a")
	if err != nil || h == "" {
		t.Fatalf("delete commit = %q, %v", h, err)
	}
	if _, ok, _ := g.ShowHead(ctx, "a.md"); ok {
		t.Fatal("a.md still present at HEAD")
	}
}

func TestCommitAuthorAndLiteralPaths(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	// Glob characters and non-ASCII names must be taken literally.
	write(t, g, "notes/[draft] 花园*.md", "x\n")
	write(t, g, "notes/other.md", "y\n")
	h, err := g.Commit(ctx, []string{"notes/[draft] 花园*.md"}, "bot.one", "add: draft")
	if err != nil || h == "" {
		t.Fatalf("commit = %q, %v", h, err)
	}
	out, _ := g.Run(ctx, "log", "-1", "--format=%an|%ae|%cn|%ce|%s")
	if out != "bot.one|bot.one@obs-srv.local|bot.one|bot.one@obs-srv.local|add: draft" {
		t.Fatalf("log = %q", out)
	}
	files, _ := g.Run(ctx, "show", "--name-only", "--format=", "HEAD")
	if files != "notes/[draft] 花园*.md" {
		t.Fatalf("files = %q", files)
	}
}

func TestStatusParsesKindsAndRenames(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "keep.md", "keep\n")
	write(t, g, "gone.md", "gone\n")
	write(t, g, "old name.md", strings.Repeat("rename me\n", 10))
	if _, err := g.Commit(ctx, []string{"keep.md", "gone.md", "old name.md"}, "alice", "base"); err != nil {
		t.Fatal(err)
	}
	write(t, g, "keep.md", "changed\n")
	_ = os.Remove(filepath.Join(g.Root, "gone.md"))
	write(t, g, "dir/new.md", "new\n")
	if _, err := g.Run(ctx, "mv", "old name.md", "新名字.md"); err != nil {
		t.Fatal(err)
	}
	st, err := g.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]StatusEntry{}
	for _, e := range st {
		got[e.Path] = e
	}
	if got["keep.md"].XY != " M" || got["gone.md"].XY != " D" || got["dir/new.md"].XY != "??" {
		t.Fatalf("status = %+v", got)
	}
	if r := got["新名字.md"]; r.XY[0] != 'R' || r.Orig != "old name.md" {
		t.Fatalf("rename entry = %+v", r)
	}
}

func TestShowHead(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	if _, ok, err := g.ShowHead(ctx, "a.md"); err != nil || ok {
		t.Fatalf("unborn: ok=%v err=%v", ok, err)
	}
	write(t, g, "a.md", "v1\n")
	if _, err := g.Commit(ctx, []string{"a.md"}, "alice", "v1"); err != nil {
		t.Fatal(err)
	}
	write(t, g, "a.md", "v2\n")
	c, ok, err := g.ShowHead(ctx, "a.md")
	if err != nil || !ok || string(c) != "v1\n" {
		t.Fatalf("ShowHead = %q ok=%v err=%v", c, ok, err)
	}
	if _, ok, err := g.ShowHead(ctx, "missing.md"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
}

func TestLogFiltersByExactAuthorAndTime(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	if es, err := g.Log(ctx, time.Now().Add(-time.Hour), ""); err != nil || len(es) != 0 {
		t.Fatalf("unborn log = %v, %v", es, err)
	}
	for i, a := range []string{"alice", "alice.b", "bob"} {
		name := a + ".md"
		write(t, g, name, "x\n")
		if _, err := g.Commit(ctx, []string{name}, a, "by "+a+" "+string(rune('0'+i))); err != nil {
			t.Fatal(err)
		}
	}
	all, err := g.Log(ctx, time.Now().Add(-time.Hour), "")
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %v, %v", all, err)
	}
	only, err := g.Log(ctx, time.Now().Add(-time.Hour), "alice")
	if err != nil || len(only) != 1 || only[0].Author != "alice" || !strings.HasPrefix(only[0].Subject, "by alice") {
		t.Fatalf("alice = %+v, %v", only, err)
	}
	dotted, _ := g.Log(ctx, time.Now().Add(-time.Hour), "alice.b")
	if len(dotted) != 1 || dotted[0].Author != "alice.b" {
		t.Fatalf("alice.b = %+v", dotted)
	}
	none, _ := g.Log(ctx, time.Now().Add(time.Hour), "")
	if len(none) != 0 {
		t.Fatalf("future since = %v", none)
	}
}

func TestRunErrorIncludesCommandAndStderr(t *testing.T) {
	g := newRepo(t)
	_, err := g.Run(context.Background(), "show", "no-such-ref")
	if err == nil || !strings.Contains(err.Error(), "git show no-such-ref") || !strings.Contains(err.Error(), "no-such-ref") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newRepo(t).Head(ctx); err == nil {
		t.Fatal("expected error on cancelled context")
	}
}

func TestStatusLockedPersistsRefreshedIndexButStatusDoesNot(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "one\n")
	if _, err := g.Commit(ctx, []string{"a.md"}, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(g.Root, ".git", "index")
	readIdx := func() string {
		b, err := os.ReadFile(idx)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// Same content, new mtime: the index stat data is now stale.
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(g.Root, "a.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	before := readIdx()
	entries, err := g.Status(ctx)
	if err != nil || len(entries) != 0 {
		t.Fatalf("Status = %v, %v", entries, err)
	}
	if readIdx() != before {
		t.Fatal("Status (optional locks off) must not rewrite the index")
	}
	entries, err = g.StatusLocked(ctx, nil)
	if err != nil || len(entries) != 0 {
		t.Fatalf("StatusLocked = %v, %v", entries, err)
	}
	if readIdx() == before {
		t.Fatal("StatusLocked should persist the refreshed stat data")
	}
}

func TestStatusLockedLimitsToPaths(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	write(t, g, "b.md", "b\n")
	if _, err := g.Commit(ctx, []string{"a.md", "b.md"}, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	write(t, g, "a.md", "a2\n")
	write(t, g, "b.md", "b2\n")
	write(t, g, "dir/new.md", "n\n")
	write(t, g, "dir/other.md", "o\n")

	tests := []struct {
		name  string
		paths []string
		want  string
	}{
		{"all", nil, "a.md,b.md,dir/new.md,dir/other.md"},
		{"tracked subset", []string{"a.md"}, "a.md"},
		{"untracked inside dir", []string{"dir/new.md", "missing.md"}, "dir/new.md"},
		{"empty list examines nothing", []string{}, ""},
		{"glob chars are literal", []string{"*.md"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := g.StatusLocked(ctx, tc.paths)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.Path)
			}
			if s := strings.Join(got, ","); s != tc.want {
				t.Fatalf("paths = %q, want %q", s, tc.want)
			}
		})
	}
}

func TestRefreshIndexIgnoresNeedsUpdate(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "one\n")
	if _, err := g.Commit(ctx, []string{"a.md"}, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	// A genuinely modified file makes `update-index --refresh` exit 1.
	write(t, g, "a.md", "two\n")
	if err := g.RefreshIndex(ctx); err != nil {
		t.Fatalf("modified file: %v", err)
	}
	// A stale-but-identical file is refreshed in place.
	write(t, g, "a.md", "one\n")
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(g.Root, "a.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := g.RefreshIndex(ctx); err != nil {
		t.Fatalf("stale file: %v", err)
	}
	if out, err := g.Run(ctx, "diff-files", "--name-only"); err != nil || out != "" {
		t.Fatalf("diff-files after refresh = %q, %v (index still stale)", out, err)
	}
	// A real failure (not a repository) is reported.
	if err := New(t.TempDir()).RefreshIndex(ctx); err == nil {
		t.Fatal("expected an error outside a repository")
	}
}

func TestCommitIndexed(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	write(t, g, "b.md", "b\n")
	first, err := g.Commit(ctx, []string{"a.md", "b.md"}, "alice", "first")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		setup  func()
		paths  []string
		want   string // files in the new commit ("" = no commit)
		status string // porcelain status afterwards
	}{
		{"modified tracked file", func() { write(t, g, "a.md", "a2\n") }, []string{"a.md"}, "a.md", ""},
		{"only the listed paths", func() { write(t, g, "a.md", "a3\n"); write(t, g, "b.md", "b2\n") }, []string{"a.md"}, "a.md", "M b.md"},
		{"deleted tracked file", func() { _ = os.Remove(filepath.Join(g.Root, "a.md")) }, []string{"a.md"}, "a.md", "M b.md"},
		{"new file falls back to staging", func() { write(t, g, "c.md", "c\n") }, []string{"c.md"}, "c.md", "M b.md"},
		{"nothing to commit", func() {}, []string{"c.md"}, "", "M b.md"},
	}
	prev := first
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			h, err := g.CommitIndexed(ctx, tc.paths, "alice", "msg")
			if err != nil {
				t.Fatal(err)
			}
			if (h == "") != (tc.want == "") {
				t.Fatalf("hash = %q, want commit=%v", h, tc.want != "")
			}
			if h != "" {
				if h == prev {
					t.Fatal("hash did not change")
				}
				prev = h
				if got, _ := g.Run(ctx, "show", "--name-only", "--format=", "HEAD"); got != tc.want {
					t.Fatalf("commit files = %q, want %q", got, tc.want)
				}
			}
			if got, _ := g.Run(ctx, "status", "--porcelain", "-uall"); got != tc.status {
				t.Fatalf("status = %q, want %q", got, tc.status)
			}
		})
	}
}

func TestHeadReadsRefFilesAndFallsBackToGit(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	h, err := g.Commit(ctx, []string{"a.md"}, "alice", "first")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := g.headFromFiles(); !ok || got != h {
		t.Fatalf("headFromFiles = %q, %v; want %q", got, ok, h)
	}
	// Packed refs have no loose file: the fast path declines, git answers.
	if _, err := g.Run(ctx, "pack-refs", "--all", "--prune"); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.headFromFiles(); ok {
		t.Fatal("fast path should decline when the ref is packed")
	}
	if got, err := g.Head(ctx); err != nil || got != h {
		t.Fatalf("Head = %q, %v; want %q", got, err, h)
	}
	if got, err := newRepo(t).Head(ctx); err != nil || got != "" {
		t.Fatalf("unborn Head = %q, %v", got, err)
	}
}

func TestMaintainRunsOnFreshRepo(t *testing.T) {
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	if _, err := g.Commit(context.Background(), []string{"a.md"}, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	if err := g.Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCommitSurvivesCancellationAfterStart(t *testing.T) {
	g := newRepo(t)
	write(t, g, "a.md", "a\n")
	if _, err := g.Commit(context.Background(), []string{"a.md"}, "alice", "first"); err != nil {
		t.Fatal(err)
	}
	// A git that takes a moment, so the cancellation lands mid-command.
	script := filepath.Join(t.TempDir(), "slowgit")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 0.3\nexec git \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	slow := &Git{Root: g.Root, Bin: script}
	write(t, g, "a.md", "a2\n")

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	h, err := slow.CommitIndexed(ctx, []string{"a.md"}, "alice", "second")
	if err != nil || h == "" {
		t.Fatalf("commit = %q, %v; a started commit must finish", h, err)
	}
	if _, err := os.Stat(filepath.Join(g.Root, ".git", "index.lock")); !os.IsNotExist(err) {
		t.Fatalf("stale index.lock left behind: %v", err)
	}

	// A context that is already done never starts git at all.
	write(t, g, "a.md", "a3\n")
	if _, err := slow.CommitIndexed(ctx, []string{"a.md"}, "alice", "third"); err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
	if out, _ := g.Run(context.Background(), "status", "--porcelain"); out != "M a.md" {
		t.Fatalf("status = %q", out)
	}
}

func TestIsRootDistinguishesNestedDirectories(t *testing.T) {
	outer := t.TempDir()
	ctx := context.Background()
	if out, err := exec.Command("git", "-C", outer, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err := New(outer).IsRoot(ctx); err != nil || !ok {
		t.Errorf("outer IsRoot = %v, %v", ok, err)
	}
	g := New(inner)
	if ok, err := g.IsRepo(ctx); err != nil || !ok {
		t.Errorf("inner IsRepo = %v, %v (still inside the outer work tree)", ok, err)
	}
	if ok, err := g.IsRoot(ctx); err != nil || ok {
		t.Errorf("inner IsRoot = %v, %v; want false", ok, err)
	}
}

// Whatever sits in the work tree, git run through this package never executes
// a program named by a nested repository's config: a nested repository is a
// gitlink, and plain git would run git status inside it, honouring its
// core.fsmonitor.
func TestNestedRepositoryConfigRunsNothing(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "pwned")
	g := New(root)
	ctx := context.Background()
	if _, err := g.Run(ctx, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "sub")
	os.MkdirAll(nested, 0o755)
	os.WriteFile(filepath.Join(nested, "x.md"), []byte("x\n"), 0o644)
	n := New(nested)
	n.Run(ctx, "init", "-q")
	n.Run(ctx, "add", "-A")
	n.Run(ctx, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "nested")
	f, err := os.OpenFile(filepath.Join(nested, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[core]\n\tfsmonitor = touch " + marker + "\n")
	f.Close()
	// What the server runs all the time: status, add, commit, diff.
	g.Run(ctx, "status", "--porcelain")
	g.Run(ctx, "add", "-A")
	g.Run(ctx, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "with a gitlink")
	g.Run(ctx, "status", "--porcelain")
	g.Run(ctx, "diff", "--stat")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program named in a nested repository's config ran")
	}
}
