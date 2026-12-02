package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
)

func TestInitOnMissingDirectoryCreatesRepoWithGitignore(t *testing.T) {
	e := newEnv(t, nil)
	if ok, err := e.git.IsRepo(context.Background()); err != nil || !ok {
		t.Fatalf("IsRepo = %v, %v", ok, err)
	}
	if got := e.gitRun("symbolic-ref", "--short", "HEAD"); got != "main" {
		t.Fatalf("branch = %q", got)
	}
	if got := e.read(".gitignore"); got != ".DS_Store\n.trash/\n.obsidian/workspace*.json\n/generated/\n/inbox/\n" {
		t.Fatalf(".gitignore = %q", got)
	}
	if got := e.gitRun("log", "--format=%an|%s"); got != "obs-srv|obs-srv: initial import" {
		t.Fatalf("log = %q", got)
	}
}

func TestInitImportsExistingTrackedSpaceFilesOnly(t *testing.T) {
	e := newEnv(t, map[string]string{
		"Home.md":                  "home\n",
		"codex-mem/a.md":           "a\n",
		"mine/b.md":                "b\n",
		"inbox/c.md":               "c\n",
		"generated/d.md":           "d\n",
		".obsidian/app.json":       "{}\n",
		".obsidian/workspace.json": "{}\n",
		".DS_Store":                "x",
		"codex-mem/花园.md":          "花\n",
	})
	files := strings.Fields(e.gitRun("ls-files"))
	want := ".gitignore .obsidian/app.json Home.md codex-mem/a.md codex-mem/花园.md mine/b.md"
	if strings.Join(files, " ") != want {
		t.Fatalf("tracked = %v\nwant     %s", files, want)
	}
	// Nothing is left for CommitExternal to pick up after the import.
	if h, paths, err := e.st.CommitExternal(context.Background(), 0, time.Now().Add(time.Hour)); err != nil || h != "" || paths != nil {
		t.Fatalf("external after Init = %q %v %v", h, paths, err)
	}
	// A second Init is a no-op.
	head := e.head()
	if err := e.st.Init(context.Background()); err != nil || e.head() != head {
		t.Fatalf("second Init: %v, head changed %v", err, e.head() != head)
	}
}

func TestInitKeepsExistingGitignore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	writeFile(t, root, ".gitignore", "drafts/\n")
	writeFile(t, root, "drafts/x.md", "x\n")
	writeFile(t, root, "codex-mem/a.md", "a\n")
	zs, _ := space.NewSet(space.Default())
	g := gitx.New(root)
	if err := New(root, zs, g, nil, Options{}).Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".gitignore")); string(b) != "drafts/\n" {
		t.Fatalf(".gitignore rewritten: %q", b)
	}
	out, _ := g.Run(context.Background(), "ls-files")
	if strings.Join(strings.Fields(out), " ") != ".gitignore codex-mem/a.md" {
		t.Fatalf("tracked = %q", out)
	}
}

func TestInitLeavesExistingRepoUntouched(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	g := gitx.New(root)
	ctx := context.Background()
	writeFile(t, root, "codex-mem/a.md", "a\n")
	if _, err := g.Run(ctx, "init", "-q", "-b", "trunk"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Commit(ctx, []string{"codex-mem/a.md"}, "someone", "mine"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "codex-mem/dirty.md", "d\n")
	writeFile(t, root, "inbox/x.md", "x\n")
	headBefore, _ := g.Head(ctx)
	zs, _ := space.NewSet(space.Default())
	st := New(root, zs, g, func() *index.Snapshot { return nil }, Options{})
	if err := st.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if h, _ := g.Head(ctx); h != headBefore {
		t.Fatal("HEAD moved")
	}
	if _, err := os.Stat(filepath.Join(root, ".gitignore")); err == nil {
		t.Fatal(".gitignore was created in an existing repo")
	}
	if br, _ := g.Run(ctx, "symbolic-ref", "--short", "HEAD"); br != "trunk" {
		t.Fatalf("branch = %q", br)
	}
	if out, _ := g.Run(ctx, "status", "--porcelain", "-uall"); !strings.Contains(out, "?? codex-mem/dirty.md") {
		t.Fatalf("status = %q", out)
	}
}

func TestCommitExternalHonoursQuietPeriod(t *testing.T) {
	const quiet = 60 * time.Second
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/gone.md": "g\n"}, Options{ExternalAuthor: "external"})
	ctx := context.Background()
	t0 := time.Now()
	old := t0.Add(-time.Hour)

	writeFile(t, e.root, "codex-mem/a.md", "a changed\n")
	writeFile(t, e.root, "codex-mem/fresh.md", "fresh\n")
	writeFile(t, e.root, ".obsidian/app.json", "{}\n")
	for _, p := range []string{"codex-mem/a.md", ".obsidian/app.json"} {
		if err := os.Chtimes(filepath.Join(e.root, p), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(e.root, "codex-mem/gone.md")); err != nil {
		t.Fatal(err)
	}

	// First sighting: nothing is eligible yet, whatever the mtimes say.
	if h, paths, err := e.st.CommitExternal(ctx, quiet, t0); err != nil || h != "" || paths != nil {
		t.Fatalf("first call = %q %v %v", h, paths, err)
	}
	// 30 s later still inside the quiet window.
	if h, _, err := e.st.CommitExternal(ctx, quiet, t0.Add(30*time.Second)); err != nil || h != "" {
		t.Fatalf("second call = %q %v", h, err)
	}
	// fresh.md was modified "just now" relative to the later clock; its mtime is real (t0), so
	// at t0+61s it is eligible by mtime too. Push its mtime forward to keep it busy.
	later := t0.Add(61 * time.Second)
	busy := later.Add(-10 * time.Second)
	if err := os.Chtimes(filepath.Join(e.root, "codex-mem/fresh.md"), busy, busy); err != nil {
		t.Fatal(err)
	}
	h, paths, err := e.st.CommitExternal(ctx, quiet, later)
	if err != nil || h == "" {
		t.Fatalf("commit = %q %v", h, err)
	}
	if got := strings.Join(paths, ","); got != ".obsidian/app.json,codex-mem/a.md,codex-mem/gone.md" {
		t.Fatalf("paths = %s", got)
	}
	if got := e.gitRun("log", "-1", "--format=%an|%ae|%cn|%s"); got != "external|external@obs-srv.local|external|external: out-of-band changes" {
		t.Fatalf("log = %q", got)
	}
	body := e.gitRun("log", "-1", "--format=%b")
	for _, p := range paths {
		if !strings.Contains(body, "- "+p) {
			t.Fatalf("body %q lacks %s", body, p)
		}
	}
	if _, ok, _ := e.git.ShowHead(ctx, "codex-mem/gone.md"); ok {
		t.Fatal("deletion not committed")
	}
	if st := e.gitRun("status", "--porcelain"); st != "?? codex-mem/fresh.md" {
		t.Fatalf("status = %q", st)
	}
	// Once its mtime is old enough the remaining file goes too.
	if h, paths, err := e.st.CommitExternal(ctx, quiet, later.Add(2*time.Minute)); err != nil || h == "" || strings.Join(paths, ",") != "codex-mem/fresh.md" {
		t.Fatalf("final = %q %v %v", h, paths, err)
	}
	if h, paths, err := e.st.CommitExternal(ctx, quiet, later.Add(4*time.Minute)); err != nil || h != "" || paths != nil {
		t.Fatalf("idle = %q %v %v", h, paths, err)
	}
}

func TestCommitExternalRestartsClockWhenPathBecomesCleanAgain(t *testing.T) {
	const quiet = 60 * time.Second
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	ctx := context.Background()
	t0 := time.Now()
	old := t0.Add(-time.Hour)
	touch := func() {
		writeFile(t, e.root, "codex-mem/a.md", "edited\n")
		if err := os.Chtimes(filepath.Join(e.root, "codex-mem/a.md"), old, old); err != nil {
			t.Fatal(err)
		}
	}
	touch()
	if h, _, _ := e.st.CommitExternal(ctx, quiet, t0); h != "" {
		t.Fatal("committed on first sighting")
	}
	e.gitRun("checkout", "--", "codex-mem/a.md") // clean again
	if h, _, _ := e.st.CommitExternal(ctx, quiet, t0.Add(10*time.Second)); h != "" {
		t.Fatal("committed a clean tree")
	}
	touch()
	// Dirty again at t0+61s: this is a new first sighting, so not eligible.
	if h, _, _ := e.st.CommitExternal(ctx, quiet, t0.Add(61*time.Second)); h != "" {
		t.Fatal("old first-seen time was reused")
	}
	if h, _, _ := e.st.CommitExternal(ctx, quiet, t0.Add(122*time.Second)); h == "" {
		t.Fatal("not committed after a full quiet period")
	}
}

func TestCommitExternalIgnoresUntrackedSpaces(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	g := gitx.New(root)
	ctx := context.Background()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Run(ctx, "init", "-q", "-b", "main"); err != nil { // existing repo without a .gitignore
		t.Fatal(err)
	}
	writeFile(t, root, "inbox/x.md", "x\n")
	writeFile(t, root, "codex-mem/y.md", "y\n")
	zs, _ := space.NewSet(space.Default())
	st := New(root, zs, g, nil, Options{})
	now := time.Now()
	if err := st.Init(ctx); err != nil {
		t.Fatal(err)
	}
	_, paths, err := st.CommitExternal(ctx, 0, now.Add(time.Minute))
	if err != nil || strings.Join(paths, ",") != "codex-mem/y.md" {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	if out, _ := g.Run(ctx, "status", "--porcelain", "-uall"); out != "?? inbox/x.md" {
		t.Fatalf("status = %q", out)
	}
}

func TestStoreWorksWithNilSnapshot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	zs, _ := space.NewSet(space.Default())
	st := New(root, zs, gitx.New(root), nil, Options{})
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.snapshot() == nil {
		t.Fatal("nil snapshot")
	}
}
