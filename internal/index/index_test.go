package index

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/space"
)

const sampleVault = "../../testdata/vault"

func newTestIndex(t *testing.T, root string) *Index {
	t.Helper()
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	ix := New(root, zs)
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	return ix
}

// copyDir copies a directory tree (regular files only) for tests that modify it.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

const cmIndexPath = "codex-mem/_index.md"

var indexFiles = []string{
	"codex-mem/_index.md", "codex-mem/topic/_index.md", "codex-mem/记忆/_index.md",
	"generated/report/_index.md", "mine/_index.md",
}

// linkWant is the hand-written expectation for one link of the sample vault.
type linkWant struct {
	source, raw string
	kind        ResolutionKind
	path        string   // Resolved, ViaAlias, Self
	cands       []string // Ambiguous, or all matches of a tie-break-resolved link
}

func res(source, raw, path string) linkWant { return linkWant{source, raw, Resolved, path, nil} }
func unres(source, raw string) linkWant     { return linkWant{source, raw, Unresolved, "", nil} }
func amb(source, raw string, c ...string) linkWant {
	return linkWant{source, raw, Ambiguous, "", c}
}
func tie(source, raw, path string, c ...string) linkWant {
	return linkWant{source, raw, Resolved, path, c}
}
func alias(source, raw, path string) linkWant { return linkWant{source, raw, ViaAlias, path, nil} }
func self(source, raw, path string) linkWant  { return linkWant{source, raw, Self, path, nil} }

func TestSampleVaultLinkResolution(t *testing.T) {
	const (
		agents   = "AGENTS.md"
		overview = "Garden Overview.md"
		cmAgents = "codex-mem/AGENTS.md"
		soil     = "codex-mem/topic/soil.md"
		watering = "codex-mem/topic/watering.md"
		compost  = "codex-mem/topic/compost.md"
		pests    = "codex-mem/topic/pests.md"
		seeds    = "codex-mem/topic/seeds.md"
		cmIndex  = "codex-mem/_index.md"
		profile  = "codex-mem/记忆/画像.md"
		prefs    = "codex-mem/记忆/菜谱偏好.md"
		pasta    = "codex-mem/cooking/pasta.md"
		risotto  = "codex-mem/cooking/Risotto.md"
		sour     = "codex-mem/cooking/sourdough.md"
		lisbon   = "codex-mem/travel/lisbon.md"
		kyoto    = "codex-mem/travel/kyoto.md"
		packing  = "codex-mem/travel/packing-list.md"
		draft    = "codex-mem/travel/v1.2.md"
		curry    = "mine/recipes/curry.md"
		osaka    = "mine/trips/osaka.md"
		journal  = "mine/journal.md"
		canvas   = "boards/garden-board.canvas"
		leaf     = "img/leaf.png"
	)
	want := []linkWant{
		// root
		res("AGENTS.md", "[[codex-mem/AGENTS]]", cmAgents),
		res("AGENTS.md", "[[Garden Overview]]", overview),
		tie("AGENTS.md", "[[AGENTS]]", agents, agents, cmAgents),
		res("Garden Overview.md", "[[topic/soil]]", soil),
		res("Garden Overview.md", "[[topic/watering#Watering]]", watering),
		res("Garden Overview.md", "[[topic/compost.md]]", compost),
		res("Garden Overview.md", "[[Topic/Pests]]", pests),
		res("Garden Overview.md", "[[garden-board.canvas]]", canvas),
		res("Garden Overview.md", "![[img/leaf.png]]", leaf),
		unres("Garden Overview.md", "[[Planting Calendar]]"),
		res("_templates/daily.md", "[[Garden Overview]]", overview),

		// codex-mem top level
		tie(cmAgents, "[[_index]]", cmIndex, indexFiles...),
		res(cmAgents, "[[记忆/_index]]", "codex-mem/记忆/_index.md"),
		res(cmAgents, "[[/AGENTS]]", agents),
		res(cmIndex, "[[topic/soil|Soil basics]]", soil),
		res(cmIndex, "[[cooking/pasta]]", pasta),
		res(cmIndex, "[[cooking/Risotto]]", risotto),
		res(cmIndex, "[[travel/lisbon]]", lisbon),
		res(cmIndex, "[[记忆/画像]]", profile),
		res(cmIndex, "[[/codex-mem/AGENTS]]", cmAgents),
		res(cmIndex, "[[../mine/journal]]", journal),
		res("codex-mem/code-samples.md", "[[soil]]", soil),
		res("codex-mem/code-samples.md", "[[pasta]]", pasta),
		res("codex-mem/code-samples.md", "[[sourdough]]", sour),
		res("codex-mem/embeds.md", "![[topic/soil]]", soil),
		res("codex-mem/embeds.md", "![[img/leaf.png]]", leaf),
		res("codex-mem/embeds.md", "![[garden-board.canvas]]", canvas),
		res("codex-mem/embeds.md", "![[sourdough#^bake-1]]", sour),
		alias("codex-mem/aliases-demo.md", "[[Dirt]]", soil),
		alias("codex-mem/aliases-demo.md", "[[土壤]]", soil),
		amb("codex-mem/aliases-demo.md", "[[Mulch]]", compost, soil),
		unres("codex-mem/aliases-demo.md", "[[Aphid Guide]]"),
		unres("codex-mem/aliases-demo.md", "[[no/such/dir/note]]"),
		res("codex-mem/aliases-demo.md", "[[watering#Watering schedule|schedule]]", watering),
		self("codex-mem/self-links.md", "[[#Local heading]]", "codex-mem/self-links.md"),
		self("codex-mem/self-links.md", "[[#^local-block]]", "codex-mem/self-links.md"),
		res("codex-mem/broken-frontmatter.md", "[[soil]]", soil),

		// codex-mem/topic
		res("codex-mem/topic/_index.md", "[[soil]]", soil),
		res("codex-mem/topic/_index.md", "[[watering]]", watering),
		res("codex-mem/topic/_index.md", "[[compost]]", compost),
		res("codex-mem/topic/_index.md", "[[pests]]", pests),
		res("codex-mem/topic/_index.md", "[[seeds]]", seeds),
		res("codex-mem/topic/_index.md", "[[../_index]]", cmIndex),
		res(soil, "[[compost]]", compost),
		res(soil, "[[Watering#Watering schedule]]", watering),
		res(watering, `[[soil\|Soil basics]]`, soil),
		res(watering, `[[compost\|Composting]]`, compost),
		self(watering, "[[#Watering schedule]]", watering),
		tie(watering, "[[_index]]", "codex-mem/topic/_index.md", indexFiles...),
		res(watering, "[[pests#^pest-1]]", pests),
		res(watering, "[[watering#^tip-1]]", watering),
		res(compost, "[[soil]]", soil),
		res(pests, "[[soil]]", soil),
		res(seeds, "[[soil]]", soil),
		unres(seeds, "[[Seed Catalog]]"),

		// codex-mem/记忆
		res("codex-mem/记忆/_index.md", "[[画像]]", profile),
		res("codex-mem/记忆/_index.md", "[[菜谱偏好]]", prefs),
		res("codex-mem/记忆/_index.md", "[[../_index]]", cmIndex),
		res(profile, "[[travel/kyoto|京都]]", kyoto),
		res(profile, "[[菜谱偏好#甜点]]", prefs),
		alias(prefs, "[[用户画像]]", profile),

		// codex-mem/cooking
		res(pasta, "[[risotto]]", risotto),
		res(pasta, "[[sourdough#^proof-1]]", sour),
		res(risotto, "[[pasta]]", pasta),
		unres(risotto, "[[Kitchen/Tools]]"),
		res(sour, "[[pasta]]", pasta),
		res("codex-mem/cooking/tea.md", "[[Kyoto]]", kyoto),

		// codex-mem/travel
		res(lisbon, "[[packing-list]]", packing),
		res(lisbon, "[[v1.2]]", draft),
		res(kyoto, "[[../topic/soil]]", soil),
		res(kyoto, "[[packing-list]]", packing),
		res(packing, "[[Lisbon]]", lisbon),
		res(packing, "[[Kyoto]]", kyoto),
		res(draft, "[[lisbon]]", lisbon),
		res("codex-mem/travel/budget.md", "[[lisbon]]", lisbon),
		res("codex-mem/travel/budget.md", "[[kyoto]]", kyoto),

		// mine
		res("mine/_index.md", "[[journal]]", journal),
		res("mine/_index.md", "[[ideas]]", "mine/ideas.md"),
		res("mine/_index.md", "[[recipes/curry]]", curry),
		res("mine/_index.md", "[[trips/osaka]]", osaka),
		res("mine/_index.md", "[[reading]]", "mine/reading.md"),
		res(journal, "[[codex-mem/topic/soil]]", soil),
		res(journal, "[[Garden Overview]]", overview),
		unres("mine/ideas.md", "[[Cold Frame]]"),
		res("mine/reading.md", "[[Garden Overview]]", overview),
		res(curry, "[[trips/osaka]]", osaka),
		res(curry, "[[codex-mem/cooking/pasta.md]]", pasta),
		res(osaka, "[[curry]]", curry),

		// inbox and generated
		res("inbox/clip-tomato-tips.md", "[[topic/soil]]", soil),
		res("inbox/clip-rome-guide.md", "[[lisbon]]", lisbon),
		res("inbox/clip-injection.md", "[[Garden Overview]]", overview),
		res("generated/report/_index.md", "[[weekly]]", "generated/report/weekly.md"),
		res("generated/report/weekly.md", "[[Garden Overview]]", overview),
	}

	type key struct{ source, raw string }
	wantByKey := make(map[key]linkWant, len(want))
	for _, w := range want {
		k := key{w.source, w.raw}
		if _, dup := wantByKey[k]; dup {
			t.Fatalf("duplicate expectation for %v", k)
		}
		wantByKey[k] = w
	}

	snap := newTestIndex(t, sampleVault).Current()
	seen := map[key]bool{}
	for source, links := range snap.Out {
		for _, l := range links {
			k := key{source, l.Raw}
			w, ok := wantByKey[k]
			if !ok {
				t.Errorf("link %q in %s has no expectation (kind=%s path=%q cands=%v)",
					l.Raw, source, l.Resolution.Kind, l.Resolution.Path, l.Resolution.Candidates)
				continue
			}
			seen[k] = true
			got := l.Resolution
			if got.Kind != w.kind || got.Path != w.path || !reflect.DeepEqual(nilIfEmpty(got.Candidates), nilIfEmpty(w.cands)) {
				t.Errorf("%s %s = {%s %q %v}, want {%s %q %v}", source, l.Raw,
					got.Kind, got.Path, got.Candidates, w.kind, w.path, w.cands)
			}
		}
	}
	for k := range wantByKey {
		if !seen[k] {
			t.Errorf("expected link %q in %s was not found in the index", k.raw, k.source)
		}
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func TestSampleVaultSnapshotShape(t *testing.T) {
	snap := newTestIndex(t, sampleVault).Current()

	if n := len(snap.Notes); n < 40 {
		t.Errorf("sample vault has %d notes, want at least 40", n)
	}
	for p := range snap.Files {
		if strings.HasPrefix(p, ".obsidian") || strings.Contains(p, "/.") {
			t.Errorf("hidden file %q was indexed", p)
		}
	}
	for _, p := range []string{"img/leaf.png", "boards/garden-board.canvas"} {
		f := snap.Files[p]
		if f == nil || len(f.SHA256) != 64 {
			t.Errorf("file %q missing or has no sha256: %+v", p, f)
		}
		if _, isNote := snap.Notes[p]; isNote {
			t.Errorf("%q must not be a note", p)
		}
	}

	spaces := map[string]string{
		"AGENTS.md":                  "root",
		"_templates/daily.md":        "root",
		"codex-mem/topic/soil.md":    "codex-mem",
		"mine/journal.md":            "mine",
		"inbox/clip-no-date.md":      "inbox",
		"generated/report/weekly.md": "generated",
		"generated/stray/orphan.md":  "generated",
		"boards/garden-board.canvas": "root",
	}
	for p, z := range spaces {
		if f := snap.Files[p]; f == nil || f.Space != z {
			t.Errorf("space of %q = %+v, want %q", p, f, z)
		}
	}

	n := snap.Notes["codex-mem/topic/soil.md"]
	if n == nil || n.Title != "soil" || n.Lower != strings.ToLower(n.Content) || n.SHA256 == "" {
		t.Fatalf("soil note not loaded properly: %+v", n)
	}
	if !reflect.DeepEqual(n.Aliases, []string{"Dirt", "土壤", "Mulch"}) {
		t.Errorf("soil aliases = %v", n.Aliases)
	}
	if got := snap.Notes["codex-mem/travel/v1.2.md"].Title; got != "v1.2" {
		t.Errorf("Title of v1.2.md = %q", got)
	}
	if e := snap.Notes["codex-mem/broken-frontmatter.md"]; e == nil || e.FrontmatterErr == "" {
		t.Errorf("broken frontmatter should be recorded but the note indexed: %+v", e)
	}
	if crlf := snap.Notes["codex-mem/travel/budget.md"]; crlf == nil || crlf.Frontmatter["kind"] != "budget" || len(crlf.Links) != 2 {
		t.Errorf("CRLF note not parsed: %+v", crlf)
	}

	// Exact path with different case is found through Lookup.
	if got, ok := snap.Lookup("CODEX-MEM/Topic/SOIL.md"); !ok || got != "codex-mem/topic/soil.md" {
		t.Errorf("Lookup case-insensitive = %q, %v", got, ok)
	}
	if _, ok := snap.Lookup("nope.md"); ok {
		t.Error("Lookup found a missing file")
	}
}

func TestSampleVaultBacklinks(t *testing.T) {
	snap := newTestIndex(t, sampleVault).Current()

	sources := func(target string) []string {
		var out []string
		for _, l := range snap.In[target] {
			out = append(out, l.Source)
		}
		sort.Strings(out)
		return out
	}
	// Self links produce no backlinks; alias and tie-break-resolved links do.
	if got := sources("codex-mem/记忆/画像.md"); !reflect.DeepEqual(got, []string{"codex-mem/_index.md", "codex-mem/记忆/_index.md", "codex-mem/记忆/菜谱偏好.md"}) {
		t.Errorf("backlinks of 画像 = %v", got)
	}
	found := false
	for _, l := range snap.In[cmIndexPath] {
		if l.Raw == "[[_index]]" && l.Source == "codex-mem/AGENTS.md" {
			found = true
		}
	}
	if !found {
		t.Errorf("tie-break-resolved link is not a backlink of %s", cmIndexPath)
	}
	for _, l := range snap.In["mine/_index.md"] {
		if l.Raw == "[[_index]]" {
			t.Errorf("tie-break loser counted as backlink: %+v", l)
		}
	}
	for _, l := range snap.In["codex-mem/self-links.md"] {
		t.Errorf("self link counted as backlink: %+v", l)
	}
	if got := sources("codex-mem/topic/watering.md"); len(got) == 0 {
		t.Error("watering has no backlinks")
	}
	// Out keeps document order and matches Note.Links one to one.
	for p, n := range snap.Notes {
		out := snap.Out[p]
		if len(out) != len(n.Links) {
			t.Errorf("%s: %d resolved links for %d parsed", p, len(out), len(n.Links))
			continue
		}
		for i := range out {
			if out[i].Raw != n.Links[i].Raw || out[i].Source != p {
				t.Errorf("%s: Out[%d] = %q from %q", p, i, out[i].Raw, out[i].Source)
			}
		}
	}
}

func fakeSnapshot(paths []string, aliases map[string][]string) *Snapshot {
	var files []*File
	var notes []*Note
	for _, p := range paths {
		files = append(files, &File{Path: p})
		if strings.HasSuffix(p, ".md") {
			n := &Note{File: File{Path: p}}
			n.Aliases = aliases[p]
			notes = append(notes, n)
		}
	}
	return Build(files, notes, time.Time{})
}

func TestResolveRules(t *testing.T) {
	snap := fakeSnapshot([]string{
		"a.md", "a", "b.md", "pic.png", "board.canvas", "v1.2.md",
		"x/b.md", "x/y/c.md", "z/y/c.md", "Docs/Guide.md", "n/same.md", "n/other/same.md", "1.2",
	}, map[string][]string{"b.md": {"Bee"}, "x/b.md": {"Bee", "Solo "}})

	tests := []struct {
		name, target, from string
		want               Resolution
	}{
		{"empty target is self", "", "x/b.md", Resolution{Kind: Self, Path: "x/b.md"}},
		{"note before same-named extensionless file", "a", "", Resolution{Kind: Resolved, Path: "a.md"}},
		{"explicit md extension", "a.md", "", Resolution{Kind: Resolved, Path: "a.md"}},
		{"extension case-insensitive", "A.MD", "", Resolution{Kind: Resolved, Path: "a.md"}},
		{"attachment as written", "pic.png", "", Resolution{Kind: Resolved, Path: "pic.png"}},
		{"canvas as written", "board.canvas", "n/same.md", Resolution{Kind: Resolved, Path: "board.canvas"}},
		{"dotted note name", "v1.2", "", Resolution{Kind: Resolved, Path: "v1.2.md"}},
		{"dotted name falls back to file", "1.2", "", Resolution{Kind: Resolved, Path: "1.2"}},
		{"case-insensitive name", "GUIDE", "", Resolution{Kind: Resolved, Path: "Docs/Guide.md"}},
		{"same folder wins", "b", "x/q.md", Resolution{Kind: Resolved, Path: "x/b.md", Candidates: []string{"b.md", "x/b.md"}}},
		{"fewest segments wins without a same-folder candidate", "b", "n/other/same.md", Resolution{Kind: Resolved, Path: "b.md", Candidates: []string{"b.md", "x/b.md"}}},
		{"same folder beats shallower candidate", "same", "n/other/q.md", Resolution{Kind: Resolved, Path: "n/other/same.md", Candidates: []string{"n/other/same.md", "n/same.md"}}},
		{"exact path wins over suffix", "x/b", "", Resolution{Kind: Resolved, Path: "x/b.md"}},
		{"relative to source dir", "y/c", "x/b.md", Resolution{Kind: Resolved, Path: "x/y/c.md"}},
		{"parent relative", "../b", "x/b.md", Resolution{Kind: Resolved, Path: "b.md"}},
		{"parent from nested dir", "../b", "x/y/c.md", Resolution{Kind: Resolved, Path: "x/b.md"}},
		{"escaping root finds nothing", "../../q", "b.md", Resolution{Kind: Unresolved}},
		{"equal depth falls back to lexicographic", "y/c", "", Resolution{Kind: Resolved, Path: "x/y/c.md", Candidates: []string{"x/y/c.md", "z/y/c.md"}}},
		{"suffix match single", "other/same", "", Resolution{Kind: Resolved, Path: "n/other/same.md"}},
		{"suffix needs a path boundary", "ocs/Guide", "", Resolution{Kind: Unresolved}},
		{"leading slash is root-relative", "/x/b", "z/y/c.md", Resolution{Kind: Resolved, Path: "x/b.md"}},
		{"leading slash does not suffix-match", "/y/c", "", Resolution{Kind: Unresolved}},
		{"leading slash bare name is root only", "/b", "x/y/c.md", Resolution{Kind: Resolved, Path: "b.md"}},
		{"leading slash bare name not found in subdir", "/c", "", Resolution{Kind: Unresolved}},
		{"alias single", "solo", "", Resolution{Kind: ViaAlias, Path: "x/b.md"}},
		{"alias ambiguous", "bee", "", Resolution{Kind: Ambiguous, Candidates: []string{"b.md", "x/b.md"}}},
		{"unresolved", "nothing", "", Resolution{Kind: Unresolved}},
		{"lone slash", "/", "", Resolution{Kind: Unresolved}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := snap.Resolve(tt.target, tt.from)
			if got.Kind != tt.want.Kind || got.Path != tt.want.Path || !reflect.DeepEqual(nilIfEmpty(got.Candidates), nilIfEmpty(tt.want.Candidates)) {
				t.Errorf("Resolve(%q, %q) = %+v, want %+v", tt.target, tt.from, got, tt.want)
			}
		})
	}
}

func TestIndexRebuildSkipsHiddenAndSymlinks(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.md", "# A\n[[b]]\n")
	write("b.md", "# B\n")
	write(".git/config", "x")
	write(".obsidian/app.json", "{}")
	write("dir/.hidden.md", "# hidden")
	write("dir/.cache/x.md", "# hidden")
	outside := t.TempDir()
	write2 := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(write2, []byte("# secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(write2, filepath.Join(root, "link.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}

	snap := newTestIndex(t, root).Current()
	var got []string
	for p := range snap.Files {
		got = append(got, p)
	}
	sort.Strings(got)
	if want := []string{"a.md", "b.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	if r := snap.Out["a.md"][0].Resolution; r.Kind != Resolved || r.Path != "b.md" {
		t.Errorf("a.md -> b = %+v", r)
	}
}

func TestIndexRebuildFollowsSymlinkedRoot(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "a.md"), []byte("# A"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "vault")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if got := len(newTestIndex(t, link).Current().Files); got != 1 {
		t.Errorf("files through symlinked root = %d, want 1", got)
	}
}

func TestIndexScanDetectsChanges(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	ctx := context.Background()
	ix := newTestIndex(t, root)
	first := ix.Current()

	changed, err := ix.Scan(ctx)
	if err != nil || len(changed) != 0 {
		t.Fatalf("Scan on unchanged vault = %v, %v", changed, err)
	}
	if ix.Current() != first {
		t.Error("snapshot was swapped although nothing changed")
	}

	// Modify, add (with a link into the new file) and remove.
	later := time.Now().Add(time.Hour)
	mod := filepath.Join(root, "mine/journal.md")
	if err := os.WriteFile(mod, []byte("# Journal\nnew text [[Fresh Note]]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(mod, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Fresh Note.md"), []byte("# Fresh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "codex-mem/topic/pests.md")); err != nil {
		t.Fatal(err)
	}

	changed, err = ix.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Fresh Note.md", "codex-mem/topic/pests.md", "mine/journal.md"}
	if !reflect.DeepEqual(changed, want) {
		t.Fatalf("changed = %v, want %v", changed, want)
	}
	snap := ix.Current()
	if snap == first {
		t.Fatal("snapshot not swapped")
	}
	if _, ok := snap.Notes["codex-mem/topic/pests.md"]; ok {
		t.Error("removed note still present")
	}
	// The journal link now resolves to the new file, and a link that pointed
	// at the removed note became unresolved: resolution depends on the whole vault.
	if r := snap.Out["mine/journal.md"][0].Resolution; r.Kind != Resolved || r.Path != "Fresh Note.md" {
		t.Errorf("journal link = %+v", r)
	}
	for _, l := range snap.Out["codex-mem/topic/_index.md"] {
		if l.Raw == "[[pests]]" && l.Resolution.Kind != Unresolved {
			t.Errorf("link to removed note = %+v", l.Resolution)
		}
	}
	// The old snapshot is untouched.
	if _, ok := first.Notes["codex-mem/topic/pests.md"]; !ok {
		t.Error("previous snapshot was mutated")
	}

	changed, err = ix.Scan(ctx)
	if err != nil || len(changed) != 0 {
		t.Errorf("second Scan = %v, %v; want no changes", changed, err)
	}
}

func TestIndexScanBuildsFirstSnapshotOnEmptyVault(t *testing.T) {
	zs, _ := space.NewSet(nil)
	ix := New(t.TempDir(), zs)
	if _, err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ix.Current() == nil {
		t.Error("Scan left no snapshot on an empty vault")
	}
}

func TestIndexHonoursContextCancellation(t *testing.T) {
	ix := New(sampleVault, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ix.Rebuild(ctx); err == nil {
		t.Error("Rebuild with cancelled context returned nil")
	}
	if _, err := ix.Scan(ctx); err == nil {
		t.Error("Scan with cancelled context returned nil")
	}
	if ix.Current() != nil {
		t.Error("cancelled run published a snapshot")
	}
}

func TestIndexMissingRootIsAnError(t *testing.T) {
	ix := New(filepath.Join(t.TempDir(), "missing"), nil)
	if err := ix.Rebuild(context.Background()); err == nil {
		t.Error("Rebuild on a missing root returned nil")
	}
}

func TestIndexRefreshHandlesAddModifyDeleteMove(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	ctx := context.Background()
	ix := newTestIndex(t, root)
	first := ix.Current()

	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mine/journal.md", "# Journal\nnew text [[Fresh Note]]\n")                   // modify
	write("Fresh Note.md", "# Fresh\n")                                                // add
	write("mine/moved/pests2.md", "# moved\n")                                         // move target
	if err := os.Remove(filepath.Join(root, "codex-mem/topic/pests.md")); err != nil { // delete / move source
		t.Fatal(err)
	}
	write("mine/hidden/.secret.md", "# hidden\n")
	if err := os.WriteFile(filepath.Join(filepath.Dir(root), "escape.md"), []byte("# outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(filepath.Dir(root), "escape.md")) })

	tests := []struct {
		name  string
		paths []string
		want  []string
	}{
		{"nothing named, nothing changes", nil, nil},
		{"unchanged file", []string{"mine/gone-already.md", "../escape.md", ""}, nil},
		{"hidden path is ignored", []string{"mine/hidden/.secret.md", ".obsidian/app.json"}, nil},
		{"all kinds at once", []string{"mine/journal.md", "Fresh Note.md", "mine/moved/pests2.md", "codex-mem/topic/pests.md", "Fresh Note.md"},
			[]string{"Fresh Note.md", "codex-mem/topic/pests.md", "mine/journal.md", "mine/moved/pests2.md"}},
		{"already refreshed", []string{"mine/journal.md", "Fresh Note.md"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := ix.Current()
			changed, err := ix.Refresh(ctx, tc.paths)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(changed, tc.want) {
				t.Fatalf("changed = %v, want %v", changed, tc.want)
			}
			if (ix.Current() != before) != (tc.want != nil) {
				t.Fatalf("snapshot swapped = %v with changes %v", ix.Current() != before, tc.want)
			}
		})
	}

	snap := ix.Current()
	if _, ok := snap.Notes["codex-mem/topic/pests.md"]; ok {
		t.Error("deleted note still present")
	}
	if _, ok := snap.Notes["mine/moved/pests2.md"]; !ok {
		t.Error("moved note missing")
	}
	if _, ok := snap.Notes["mine/hidden/.secret.md"]; ok {
		t.Error("hidden file indexed")
	}
	if r := snap.Out["mine/journal.md"][0].Resolution; r.Kind != Resolved || r.Path != "Fresh Note.md" {
		t.Errorf("journal link = %+v", r)
	}
	if _, ok := first.Notes["codex-mem/topic/pests.md"]; !ok {
		t.Error("previous snapshot was mutated")
	}

	// The cache is consistent: a full Scan finds nothing left to do, and a
	// from-scratch index over the same tree agrees with the refreshed one.
	if changed, err := ix.Scan(ctx); err != nil || len(changed) != 0 {
		t.Fatalf("Scan after Refresh = %v, %v; want no changes", changed, err)
	}
	fresh := newTestIndex(t, root).Current()
	if len(fresh.Files) != len(snap.Files) || len(fresh.Notes) != len(snap.Notes) {
		t.Fatalf("refreshed snapshot has %d files/%d notes, fresh build %d/%d",
			len(snap.Files), len(snap.Notes), len(fresh.Files), len(fresh.Notes))
	}
	for p, f := range fresh.Files {
		if g := snap.Files[p]; g == nil || g.SHA256 != f.SHA256 || g.Size != f.Size {
			t.Errorf("file %s differs between refresh and fresh build", p)
		}
	}
}

func TestIndexRefreshReloadsEvenWhenSizeAndMtimeMatch(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	ix := newTestIndex(t, root)
	p := filepath.Join(root, "mine/journal.md")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(p)
	edited := []byte(strings.Replace(string(old), "a", "b", 1)) // same size
	if len(edited) != len(old) || string(edited) == string(old) {
		t.Skip("sample note has no letter a to flip")
	}
	if err := os.WriteFile(p, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, err := ix.Refresh(context.Background(), []string{"mine/journal.md"})
	if err != nil || !reflect.DeepEqual(changed, []string{"mine/journal.md"}) {
		t.Fatalf("Refresh = %v, %v", changed, err)
	}
	if got := ix.Current().Notes["mine/journal.md"].Content; got != string(edited) {
		t.Error("content not reloaded")
	}
}

func TestIndexRefreshBeforeFirstBuildDoesAFullScan(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	zs, _ := space.NewSet(space.Default())
	ix := New(root, zs)
	if _, err := ix.Refresh(context.Background(), []string{"mine/journal.md"}); err != nil {
		t.Fatal(err)
	}
	if s := ix.Current(); s == nil || len(s.Notes) < 40 {
		t.Fatal("no complete snapshot after the first Refresh")
	}
}

func TestIndexConcurrentRefreshScansAndReads(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	ix := newTestIndex(t, root)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				rel := "mine/gen" + strconv.Itoa(i) + ".md"
				_ = os.WriteFile(filepath.Join(root, rel), []byte("# g\n[[journal]]\n"+strings.Repeat("x", j)), 0o644)
				var err error
				if i%2 == 0 {
					_, err = ix.Refresh(ctx, []string{rel})
				} else {
					_, err = ix.Scan(ctx)
				}
				if err != nil {
					t.Error(err)
				}
				if s := ix.Current(); s == nil || len(s.Notes) < 40 {
					t.Error("reader saw an incomplete snapshot")
				}
			}
		}(i)
	}
	wg.Wait()
	if _, err := ix.Refresh(ctx, []string{"mine/gen0.md", "mine/gen1.md", "mine/gen2.md", "mine/gen3.md"}); err != nil {
		t.Fatal(err)
	}
	if changed, err := ix.Scan(ctx); err != nil || len(changed) != 0 {
		t.Fatalf("Scan after concurrent work = %v, %v", changed, err)
	}
}

func TestIndexConcurrentScansAndReads(t *testing.T) {
	root := t.TempDir()
	copyDir(t, sampleVault, root)
	ix := newTestIndex(t, root)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				p := filepath.Join(root, "mine", "gen.md")
				_ = os.WriteFile(p, []byte("# g\n[[journal]]\n"+strings.Repeat("x", i+j)), 0o644)
				if _, err := ix.Scan(ctx); err != nil {
					t.Error(err)
				}
				if s := ix.Current(); s == nil || len(s.Notes) < 40 {
					t.Error("reader saw an incomplete snapshot")
				}
			}
		}(i)
	}
	wg.Wait()
}

func BenchmarkRebuild1000Notes(b *testing.B) {
	root := b.TempDir()
	const notes, links = 1000, 10
	for i := 0; i < notes; i++ {
		dir := filepath.Join(root, "d"+string(rune('a'+i%10)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString("---\nkind: bench\nsummary: synthetic note\ntags: [bench]\n---\n# Note\n\n")
		for j := 1; j <= links; j++ {
			target := (i*7 + j*13) % notes
			switch j % 3 {
			case 0:
				sb.WriteString("See [[note")
				sb.WriteString(itoa(target))
				sb.WriteString("]] for details #bench.\n")
			case 1:
				sb.WriteString("Path link [[d")
				sb.WriteByte(byte('a' + target%10))
				sb.WriteString("/note" + itoa(target) + "|label]].\n")
			default:
				sb.WriteString("Missing [[ghost" + itoa(j) + "]] and `[[code]]`.\n")
			}
		}
		sb.WriteString("\nSome filler text to make the note a realistic size. ")
		sb.WriteString(strings.Repeat("lorem ipsum dolor sit amet ", 40))
		if err := os.WriteFile(filepath.Join(dir, "note"+itoa(i)+".md"), []byte(sb.String()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	ix := New(root, nil)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ix.Rebuild(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if got := len(ix.Current().Notes); got != notes {
		b.Fatalf("indexed %d notes, want %d", got, notes)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
