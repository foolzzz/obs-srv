package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestParseSearchSyntaxFixturesAndQueries(t *testing.T) {
	fixtures, queries, err := parseSearchSyntax(searchSyntaxData)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != 5 || len(queries) != 23 {
		t.Fatalf("got %d fixtures, %d queries", len(fixtures), len(queries))
	}
	byName := map[string]string{}
	for _, f := range fixtures {
		byName[f.File] = f.Content
	}
	if got := byName["body-only.md"]; got != "the zebra is in the body\nsecond line has Apple" {
		t.Errorf("body-only.md = %q", got)
	}
	if !strings.HasPrefix(byName["tagged.md"], "---\ntags: [fruit/apple]\n") || !strings.HasSuffix(byName["tagged.md"], "other para blue") {
		t.Errorf("tagged.md = %q", byName["tagged.md"])
	}
	for _, want := range []string{`"second line"`, "line:(red blue)", "[status:done]", "/gr[e]+n/", "(red OR zebra) -pear", "tag:#fruit/apple"} {
		found := false
		for _, q := range queries {
			found = found || q == want
		}
		if !found {
			t.Errorf("query %q missing", want)
		}
	}
}

func TestParseSearchSyntaxRejectsBadInput(t *testing.T) {
	for name, in := range map[string]string{
		"no separator":  "garbage",
		"bad quoting":   `a.md: not quoted`,
		"no queries":    `a.md: "x"`,
		"no fixtures":   "query: x",
		"unterminated":  `a.md: "x`,
		"only comments": "# nothing",
	} {
		if _, _, err := parseSearchSyntax(in); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestReadSyntaxQueriesSkipsCommentsAndBlankLines(t *testing.T) {
	f := filepath.Join(t.TempDir(), "q.txt")
	if err := os.WriteFile(f, []byte("# header\nzebra OR pear\n\n  tag:#fruit  \n#off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readSyntaxQueries(f)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"zebra OR pear", "tag:#fruit"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := readSyntaxQueries(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing file: no error")
	}
}

func TestDiffSetsIgnoresCaseAndListsExclusivePaths(t *testing.T) {
	both, onlyObs, onlySrv := diffSets([]string{"A/x.md", "b.md", "c.md"}, []string{"a/X.md", "d.md", "B.md"})
	if both != 2 || !reflect.DeepEqual(onlyObs, []string{"c.md"}) || !reflect.DeepEqual(onlySrv, []string{"d.md"}) {
		t.Errorf("both=%d onlyObs=%v onlySrv=%v", both, onlyObs, onlySrv)
	}
}

// ---- main vault ----

func syntaxRunner(m map[string]string) *fakeRunner { return &fakeRunner{searches: m} }

func jsonPaths(paths ...string) string {
	if len(paths) == 0 {
		return "[]"
	}
	return `["` + strings.Join(paths, `","`) + `"]`
}

func manyPaths(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("notes/n%03d.md", i)
	}
	return out
}

func TestSearchSyntaxMainComparesPathSets(t *testing.T) {
	big := manyPaths(201)
	r := syntaxRunner(map[string]string{
		"zebra":      jsonPaths("a.md", "b.md"),
		"red -blue":  jsonPaths("a.md", "b.md", "img.png", "c.md"), // non-markdown is dropped
		"tag:#fruit": jsonPaths(),
		"red":        jsonPaths(big...),
		"broken":     jsonPaths("a.md"),
	})
	srv := &fakeSrv{hits: map[string][]string{
		"zebra":      {"B.md", "a.md"},
		"red -blue":  {"a.md", "x.md"},
		"tag:#fruit": nil,
		"red":        big[:200],
	}}
	c := newTestComparer("notes")
	cfg := config{Bin: "obsidian", Vault: "main"}
	c.searchSyntaxMain(context.Background(), r, srv, cfg, []string{"notes", "mine"}, []string{"zebra", "red -blue", "tag:#fruit", "red"})

	got := map[string]SyntaxResult{}
	for _, q := range c.res.SearchSyntax {
		got[q.Query] = q
	}
	if z := got["zebra"]; !z.Same || z.Both != 2 || z.ObsidianCount != 2 {
		t.Errorf("zebra: %+v", z)
	}
	d := got["red -blue"]
	if d.Same || d.Both != 1 || d.ObsidianCount != 3 || !reflect.DeepEqual(d.OnlyObsidian, []string{"b.md", "c.md"}) || !reflect.DeepEqual(d.OnlyObsSrv, []string{"x.md"}) {
		t.Errorf("red -blue: %+v", d)
	}
	if e := got["tag:#fruit"]; !e.Same || e.ObsidianCount != 0 {
		t.Errorf("empty result: %+v", e)
	}
	if o := got["red"]; !o.Over200 || o.ObsidianCount != 201 || o.Both != 200 {
		t.Errorf("over 200: %+v", o)
	}

	// Only the three queries with at most 200 Obsidian paths are scored.
	c.finish()
	st := statOf(t, c.res, CatSearchSyntax, scopeMain)
	if st.Total != 3 || st.Same != 2 {
		t.Errorf("stats %+v", st)
	}
	it := findItem(t, c.res, CatSearchSyntax, ClassCopyDifferent, "red -blue")
	if !reflect.DeepEqual(it.OnlyObsidian, []string{"b.md", "c.md"}) || !reflect.DeepEqual(it.OnlyObsSrv, []string{"x.md"}) {
		t.Errorf("item %+v", it)
	}

	// Request shape.
	for _, req := range srv.searchReqs {
		if req.Mode != api.SearchObsidian || req.Limit != 200 || !reflect.DeepEqual(req.Spaces, []string{"notes", "mine"}) {
			t.Errorf("request %+v", req)
		}
	}
	var sawLimit bool
	for _, call := range r.calls {
		if len(call) == 6 && call[2] == "search" {
			sawLimit = call[4] == "limit=1000" && call[5] == "format=json" && call[1] == "vault=main"
		}
	}
	if !sawLimit {
		t.Errorf("Obsidian calls %v", r.calls)
	}

	var b strings.Builder
	writeReport(&b, c.res)
	for _, want := range []string{"## Search syntax\n", "different (only obsidian 2, only obs-srv 1)", "## Search syntax: queries with more than 200 Obsidian hits", "## Differences: search-syntax (main)", "only-obsidian=[b.md, c.md]"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, b.String())
		}
	}
}

func TestSearchSyntaxMainReportsErrorsPerQuery(t *testing.T) {
	r := syntaxRunner(map[string]string{"ok": jsonPaths("a.md")}) // "bad" is unexpected for the runner
	srv := &fakeSrv{hits: map[string][]string{"ok": {"a.md"}}}
	c := newTestComparer("notes")
	c.searchSyntaxMain(context.Background(), r, srv, config{Bin: "obsidian", Vault: "main"}, nil, []string{"bad", "ok"})
	if len(c.res.SearchSyntax) != 2 || c.res.SearchSyntax[0].Error == "" || !c.res.SearchSyntax[1].Same {
		t.Fatalf("results %+v", c.res.SearchSyntax)
	}
	c.finish()
	if st := statOf(t, c.res, CatSearchSyntax, scopeMain); st.Total != 1 {
		t.Errorf("an errored query must not be scored: %+v", st)
	}
}

func TestRunComparesSyntaxQueriesFromFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/obsidian_export.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	qf := filepath.Join(dir, "q.txt")
	if err := os.WriteFile(qf, []byte("# c\nzebra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{evalOut: "=> " + string(raw), searches: map[string]string{"zebra": jsonPaths("codex-mem/Tomato Care.md")}}
	f := fixtureSrv()
	f.hits["zebra"] = []string{"codex-mem/Tomato Care.md"}
	cfg := config{Bin: "obsidian", Vault: "main", Spaces: []string{"codex-mem", "mine"}, SyntaxQueries: qf, Out: filepath.Join(dir, "out")}
	var out strings.Builder
	if err := run(context.Background(), cfg, r, f, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), CatSearchSyntax) {
		t.Errorf("summary lacks the category:\n%s", out.String())
	}
	if len(f.searchReqs) != 1 || f.searchReqs[0].Mode != api.SearchObsidian {
		t.Fatalf("requests %+v", f.searchReqs)
	}
	spaces := f.searchReqs[0].Spaces
	if !sort.StringsAreSorted(spaces) || len(spaces) == 0 {
		t.Errorf("spaces %v", spaces)
	}
	cfg.SyntaxQueries = filepath.Join(dir, "missing.txt")
	if err := run(context.Background(), cfg, r, f, nil, &out); err == nil {
		t.Error("missing query file: no error")
	}
}

// ---- copy check ----

// simulateSearch makes both sides answer a query with the fixture notes whose
// content contains it (plain substring); path: queries list the folder.
func simulateSearch(files map[string]string) func(string) []string {
	return func(q string) []string {
		var out []string
		for p, c := range files {
			if prefix, ok := strings.CutPrefix(q, "path:"); ok {
				if strings.HasPrefix(p, prefix+"/") {
					out = append(out, p)
				}
			} else if strings.Contains(c, q) {
				out = append(out, p)
			}
		}
		sort.Strings(out)
		return out
	}
}

func TestSearchSyntaxCopyCheckComparesFileNameSets(t *testing.T) {
	copySettle, renameSettle, searchSettle = 0, 0, 0
	w := newWorld()
	w.obsSearch = simulateSearch(w.obsFiles)
	w.srvSearch = func(q string) []string {
		out := simulateSearch(w.srvFiles)(q)
		if q == "zebra" { // obs-srv misses one note and adds a note outside the fixtures
			out = append(out[1:], "other/elsewhere.md")
		}
		return out
	}
	c := runCopyChecks(t, w, copyCfg(CatSearchSyntax))

	_, queries, _ := parseSearchSyntax(searchSyntaxData)
	cat := copyCategory(CatSearchSyntax)
	st := statOf(t, c.res, cat, scopeMain)
	wantTotal := len(queries) + 1 // plus the path: query
	if st.Total != wantTotal {
		t.Fatalf("total %d, want %d: %+v", st.Total, wantTotal, st)
	}
	var diffs []Item
	for _, it := range c.res.Items {
		if it.Category == cat {
			diffs = append(diffs, it)
		}
	}
	// Only "zebra" differs.
	if len(diffs) != 1 || diffs[0].Raw != "zebra" || diffs[0].Class != ClassCopyDifferent {
		t.Fatalf("differences %+v", diffs)
	}
	if len(diffs[0].OnlyObsidian) != 1 || len(diffs[0].OnlyObsSrv) != 0 {
		t.Errorf("exclusive lists %+v", diffs[0])
	}
	// The path: query uses the real fixture folder and returns all five notes on both sides.
	var sawPath bool
	for _, req := range w.srvSearchReqs {
		if req.Mode != api.SearchObsidian || req.Limit != 200 || !reflect.DeepEqual(req.Spaces, []string{"scratch-space"}) {
			t.Errorf("request %+v", req)
		}
		sawPath = sawPath || req.Query == "path:compare-fixtures/search-syntax"
	}
	if !sawPath {
		t.Errorf("no path: query in %+v", w.srvSearchReqs)
	}
	if len(w.obsFiles) != 0 || len(w.srvFiles) != 0 {
		t.Errorf("fixtures left behind: %v %v", w.obsFiles, w.srvFiles)
	}
}

func TestSearchSyntaxCopyCheckRecordsSearchErrors(t *testing.T) {
	copySettle, renameSettle, searchSettle = 0, 0, 0
	w := newWorld()
	w.obsSearch = simulateSearch(w.obsFiles)
	w.srvSearch = nil // obs-srv search fails
	c := runCopyChecks(t, w, copyCfg(CatSearchSyntax))
	st := statOf(t, c.res, copyCategory(CatSearchSyntax), scopeMain)
	if st.Total == 0 || st.ByClass[ClassCopyError] != st.Total {
		t.Fatalf("stats %+v", st)
	}
	if it := c.res.Items[0]; !strings.Contains(it.Detail, "obs-srv: search not simulated") {
		t.Errorf("detail %q", it.Detail)
	}
}

func TestSearchSyntaxCopyCheckStopsWhenAFixtureCannotBeWritten(t *testing.T) {
	copySettle, renameSettle, searchSettle = 0, 0, 0
	w := newWorld()
	w.srvFailOn = api.OpWrite
	c := runCopyChecks(t, w, copyCfg(CatSearchSyntax))
	st := statOf(t, c.res, copyCategory(CatSearchSyntax), scopeMain)
	if st.Total != 1 || st.ByClass[ClassCopyError] != 1 {
		t.Errorf("stats %+v", st)
	}
}
