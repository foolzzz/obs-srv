package store

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/zone"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// newSampleEnv copies testdata/vault into a temp dir and wires the store to a
// real index.
func newSampleEnv(t *testing.T) (*env, *index.Index) {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "vault")
	root := filepath.Join(t.TempDir(), "vault")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(root, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	zs, err := zone.NewSet(zone.Default())
	if err != nil {
		t.Fatal(err)
	}
	ix := index.New(root, zs)
	g := gitx.New(root)
	st := New(root, zs, g, ix.Current, Options{})
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, root: root, st: st, git: g, zones: zs}, ix
}

func TestSampleVaultMoveRewritesBacklinksAndIndexFollows(t *testing.T) {
	ctx := context.Background()
	e, ix := newSampleEnv(t)
	const old, dst = "codex-mem/cooking/sourdough.md", "codex-mem/baking/country-loaf.md"

	// Add the link shapes the sample vault lacks: alias and escaped pipe in a table.
	extra := "# Extra\n\nLoaf: [[sourdough|the loaf]].\n\n| item | link |\n|---|---|\n| bread | [[sourdough\\|cell]] |\n"
	e.mustApply("bob", "add link shapes", api.Op{Op: api.OpWrite, Path: "codex-mem/extra.md", SHA256: ptr(""), Content: extra})
	if _, err := ix.Scan(ctx); err != nil {
		t.Fatal(err)
	}

	before := map[string]string{}
	for _, p := range []string{"codex-mem/embeds.md", "codex-mem/cooking/pasta.md", "codex-mem/code-samples.md", "codex-mem/extra.md"} {
		before[p] = e.read(p)
	}
	r := e.mustApply("bob", "rename sourdough", mvOp(e, old, dst))

	want := map[string]string{
		"codex-mem/embeds.md":        strings.Replace(before["codex-mem/embeds.md"], "![[sourdough#^bake-1]]", "![[country-loaf#^bake-1]]", 1),
		"codex-mem/cooking/pasta.md": strings.Replace(before["codex-mem/cooking/pasta.md"], "[[sourdough#^proof-1]]", "[[country-loaf#^proof-1]]", 1),
		"codex-mem/code-samples.md":  strings.Replace(before["codex-mem/code-samples.md"], "Trailing: [[sourdough]]", "Trailing: [[country-loaf]]", 1),
		"codex-mem/extra.md":         strings.NewReplacer("[[sourdough|the loaf]]", "[[country-loaf|the loaf]]", "[[sourdough\\|cell]]", "[[country-loaf\\|cell]]").Replace(before["codex-mem/extra.md"]),
	}
	for p, w := range want {
		if w == before[p] {
			t.Fatalf("test bug: %s has no expected change", p)
		}
		if got := e.read(p); got != w {
			t.Errorf("%s:\n got %q\nwant %q", p, got, w)
		}
	}
	// The sample's other [[sourdough...]] mentions inside code must stay untouched.
	if !strings.Contains(e.read("codex-mem/code-samples.md"), "[[fake-in-fence]]") {
		t.Error("code content changed")
	}
	for p := range want {
		found := false
		for _, rw := range r.Rewritten {
			found = found || rw == p
		}
		if !found {
			t.Errorf("%s missing from Rewritten %v", p, r.Rewritten)
		}
	}
	// Only the hidden directory, which the initial import skips, may be untracked.
	if st := e.gitRun("status", "--porcelain"); st != "?? .obsidian/" {
		t.Fatalf("tree dirty: %s", st)
	}

	// The index picks up the change and every rewritten link resolves to the new path.
	if _, err := ix.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	snap := ix.Current()
	if _, ok := snap.Lookup(old); ok {
		t.Fatal("old path still indexed")
	}
	for p := range want {
		n := 0
		for _, l := range snap.Out[p] {
			if strings.Contains(l.Raw, "country-loaf") {
				n++
				if l.Resolution.Kind != index.Resolved || l.Resolution.Path != dst {
					t.Errorf("%s: %s resolves to %+v", p, l.Raw, l.Resolution)
				}
			}
		}
		if n == 0 {
			t.Errorf("%s: no rewritten link found in index", p)
		}
	}
	if got := len(snap.In[dst]); got != 5 {
		t.Errorf("backlinks to new path = %d, want 5", got)
	}
}

func TestSampleVaultRemoveLinkedNoteNeedsForce(t *testing.T) {
	e, _ := newSampleEnv(t)
	const p = "codex-mem/topic/compost.md"
	head := e.head()
	_, err := e.apply("bob", "drop compost", api.Op{Op: api.OpRemove, Path: p, SHA256: ptr(e.sha(p))})
	ae := wantCode(t, err, api.CodeConflict)
	srcs, _ := ae.Details.([]string)
	if strings.Join(srcs, "|") != "Garden Overview.md|codex-mem/topic/_index.md|codex-mem/topic/soil.md|codex-mem/topic/watering.md" {
		t.Fatalf("details = %v", ae.Details)
	}
	if !e.exists(p) || e.head() != head {
		t.Fatal("state changed on conflict")
	}
}

func TestSampleVaultEditChineseNamedFile(t *testing.T) {
	e, ix := newSampleEnv(t)
	const p = "codex-mem/记忆/画像.md"
	r := e.mustApply("小红", "改成大阪", api.Op{Op: api.OpEdit, Path: p, SHA256: ptr(e.sha(p)), Old: "[[travel/kyoto|京都]]", New: "[[travel/kyoto|大阪]]"})
	if !strings.Contains(e.read(p), "常去[[travel/kyoto|大阪]]旅行。 #中文标签") {
		t.Fatalf("content = %q", e.read(p))
	}
	if r.Commit == "" || e.gitRun("log", "-1", "--format=%an|%s") != "小红|codex-mem: 改成大阪" {
		t.Fatalf("log = %q", e.gitRun("log", "-1", "--format=%an|%s"))
	}
	if _, err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := ix.Current().Notes[p]; n == nil || !strings.Contains(n.Content, "大阪") {
		t.Fatal("index did not pick up the edit")
	}
}
