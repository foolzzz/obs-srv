package gitx

import (
	"context"
	"os"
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
