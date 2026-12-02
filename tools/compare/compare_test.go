package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// ---- fakes ----

type fakeRunner struct {
	evalOut  string
	searches map[string]string
	cmds     map[string]string // other commands, keyed by their arguments after vault=
	cmdErrs  map[string]error
	err      error
	calls    [][]string
}

func (f *fakeRunner) Run(_ context.Context, bin string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{bin}, args...))
	if f.err != nil {
		return "", f.err
	}
	switch args[1] {
	case "eval":
		return f.evalOut, nil
	case "search":
		q := strings.TrimPrefix(args[2], "query=")
		out, ok := f.searches[q]
		if !ok {
			return "", fmt.Errorf("unexpected query %q", q)
		}
		return out, nil
	}
	key := strings.Join(args[1:], " ")
	if err := f.cmdErrs[key]; err != nil {
		return "", err
	}
	if out, ok := f.cmds[key]; ok {
		return out, nil
	}
	return "", fmt.Errorf("unexpected command %v", args)
}

type fakeSrv struct {
	extra      fakeExtra
	b2         fakeB2
	entries    []api.NoteMeta
	notes      map[string]api.ReadResult
	tags       []api.TagCount
	hits       map[string][]string
	readSizes  []int
	searchReqs []api.SearchRequest
}

func (f *fakeSrv) Ls(context.Context, api.LsRequest) (api.LsResponse, error) {
	return api.LsResponse{Entries: f.entries}, nil
}

func (f *fakeSrv) Read(_ context.Context, req api.ReadRequest) (api.ReadResponse, error) {
	f.readSizes = append(f.readSizes, len(req.Paths))
	var out api.ReadResponse
	for _, p := range req.Paths {
		r, ok := f.notes[p]
		if !ok {
			return out, api.Errorf(api.CodeNotFound, "no such note %s", p)
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}

func (f *fakeSrv) Tags(context.Context, api.TagsRequest) (api.TagsResponse, error) {
	return api.TagsResponse{Tags: f.tags}, nil
}

func (f *fakeSrv) Lint(context.Context, api.LintRequest) (api.LintResponse, error) {
	return api.LintResponse{Unresolved: []api.Link{{Source: "x"}}}, nil
}

func (f *fakeSrv) Search(_ context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	f.searchReqs = append(f.searchReqs, req)
	var resp api.SearchResponse
	for _, p := range f.hits[req.Query] {
		resp.Hits = append(resp.Hits, api.SearchHit{NoteMeta: api.NoteMeta{Path: p}})
	}
	return resp, nil
}

func note(path, space string, mod func(*api.NoteMeta)) (api.NoteMeta, api.ReadResult) {
	m := api.NoteMeta{Path: path, Space: space, Title: strings.TrimSuffix(filepath.Base(path), ".md"), IsNote: true}
	if mod != nil {
		mod(&m)
	}
	return m, api.ReadResult{NoteMeta: m}
}

// fixtureSrv mirrors testdata/obsidian_export.json with deliberate differences.
func fixtureSrv() *fakeSrv {
	f := &fakeSrv{notes: map[string]api.ReadResult{}, hits: map[string][]string{}}
	add := func(path, space string, mod func(*api.NoteMeta), links []api.Link) {
		m, r := note(path, space, mod)
		r.Outlinks = links
		f.entries = append(f.entries, m)
		f.notes[path] = r
	}
	const tc = "codex-mem/Tomato Care.md"
	add(tc, "codex-mem", func(m *api.NoteMeta) {
		m.Kind, m.Summary, m.Aliases, m.Tags = "guide", "Growing tomatoes", []string{"Tomatoes"}, []string{"garden", "veg"}
	}, []api.Link{
		{Source: tc, Line: 5, Raw: "[[Compost]]", Target: "Compost", Resolution: api.ResolvedKind, Resolved: "codex-mem/Compost.md"},
		{Source: tc, Line: 7, Raw: "[[Kyoto]]", Target: "Kyoto", Resolution: api.AmbiguousKind, Candidates: []string{"mine/trips/Kyoto.md", "mine/Kyoto.md"}},
		{Source: tc, Line: 9, Raw: "[[Humus]]", Target: "Humus", Resolution: api.AliasKind, Resolved: "codex-mem/Compost.md"},
		{Source: tc, Line: 11, Raw: "[[Missing Note]]", Target: "Missing Note", Resolution: api.UnresolvedKind},
		{Source: tc, Line: 13, Raw: "[[Pruning|how to prune]]", Target: "Pruning", Alias: "how to prune", Resolution: api.UnresolvedKind},
		{Source: tc, Line: 15, Raw: "[[Mulch]]", Target: "Mulch", Resolution: api.ResolvedKind, Resolved: "codex-mem/archive/Mulch.md"},
		{Source: tc, Line: 17, Raw: "[[#Watering]]", Fragment: "Watering", Resolution: api.SelfKind},
		{Source: tc, Line: 21, Raw: "[[Compost]]", Target: "Compost", Resolution: api.ResolvedKind, Resolved: "codex-mem/Compost.md"},
	})
	add("codex-mem/Compost.md", "codex-mem", func(m *api.NoteMeta) {
		m.Kind, m.Summary, m.Aliases, m.Tags = "note", "Turning scraps into soil", []string{"Humus"}, []string{"organic", "soil"}
	}, nil)
	add("codex-mem/guides/Pruning.md", "codex-mem", nil, nil)
	add("codex-mem/Mulch.md", "codex-mem", func(m *api.NoteMeta) { m.Kind, m.Summary = "note", "Mulch basics" }, nil)
	add("codex-mem/archive/Mulch.md", "codex-mem", nil, nil)
	add("codex-mem/New.md", "codex-mem", nil, nil)
	add("mine/Kyoto.md", "mine", func(m *api.NoteMeta) { m.Kind, m.Tags = "trip", []string{"travel"} }, nil)
	add("mine/trips/Kyoto.md", "mine", nil, nil)
	add("inbox/clip.md", "inbox", nil, []api.Link{
		{Source: "inbox/clip.md", Line: 3, Raw: "[[Nowhere]]", Target: "Nowhere", Resolution: api.UnresolvedKind},
		{Source: "inbox/clip.md", Line: 4, Raw: "[[Compost]]", Target: "Compost", Resolution: api.ResolvedKind, Resolved: "codex-mem/Compost.md"},
	})
	// Frontmatter as Read returns it. Compost's meta tags also hold an inline
	// tag, which must not count as a frontmatter tag.
	setFM := func(path string, fm map[string]any) {
		r := f.notes[path]
		r.Frontmatter = fm
		f.notes[path] = r
	}
	setFM(tc, map[string]any{"tags": []any{"garden", "veg"}, "aliases": []any{"Tomatoes"}})
	setFM("codex-mem/Compost.md", map[string]any{"tags": "organic", "aliases": []any{"Humus"}})
	setFM("mine/Kyoto.md", map[string]any{"tag": "travel"})
	f.entries = append(f.entries, api.NoteMeta{Path: "codex-mem/diagram.png", Space: "codex-mem"})
	f.tags = []api.TagCount{
		{Tag: "garden", Count: 1, Notes: []string{tc}},
		{Tag: "veg", Count: 1, Notes: []string{tc}},
		{Tag: "soil", Count: 1, Notes: []string{"codex-mem/Compost.md"}},
		{Tag: "organic", Count: 1, Notes: []string{"codex-mem/Compost.md"}},
		{Tag: "travel", Count: 2, Notes: []string{"mine/Kyoto.md", "inbox/clip.md"}},
	}
	f.hits["tomato"] = []string{tc, "codex-mem/Compost.md", "mine/Kyoto.md"}
	return f
}

func loadObsFixture(t *testing.T) *obsExport {
	t.Helper()
	raw, err := os.ReadFile("testdata/obsidian_export.json")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{evalOut: "=> " + string(raw) + "\n"}
	obs, err := exportObsidian(context.Background(), r, "obsidian", "demo")
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func statOf(t *testing.T, res *Result, cat, scope string) Stats {
	t.Helper()
	for _, s := range res.Summary {
		if s.Category == cat && s.Scope == scope {
			return s
		}
	}
	t.Fatalf("no stats for %s/%s", cat, scope)
	return Stats{}
}

func findItem(t *testing.T, res *Result, cat, class, raw string) Item {
	t.Helper()
	for _, it := range res.Items {
		if it.Category == cat && it.Class == class && (raw == "" || it.Raw == raw || it.Path == raw) {
			return it
		}
	}
	t.Fatalf("no item %s/%s/%s in %+v", cat, class, raw, res.Items)
	return Item{}
}

func buildResult(t *testing.T) *Result {
	t.Helper()
	srv, err := exportSrv(context.Background(), fixtureSrv())
	if err != nil {
		t.Fatal(err)
	}
	return compare(loadObsFixture(t), srv, []string{"codex-mem", "mine"})
}

// ---- tests ----

func TestExtractJSON(t *testing.T) {
	tests := []struct {
		name, in string
		ok       bool
	}{
		{"plain", `{"a":1}`, true},
		{"arrow prefix", "=> {\"a\":{\"b\":2}}\n", true},
		{"noise around", "loading...\n=> {\"a\":1}\ndone", true},
		{"quoted string value", `=> "{\"a\":1}"`, true},
		{"no json", "Error: vault not found", false},
		{"truncated", `=> {"a":`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := extractJSON(tt.in)
			if (err == nil) != tt.ok {
				t.Fatalf("err=%v want ok=%v", err, tt.ok)
			}
			if tt.ok {
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err != nil {
					t.Fatalf("result is not JSON: %v", err)
				}
			}
		})
	}
}

func TestParseSearchOutput(t *testing.T) {
	out := strings.Join([]string{
		"=> codex-mem/Tomato Care.md",
		"- codex-mem/Compost.md (2 matches)",
		`"mine/Kyoto.md"`,
		"1. inbox/clip.md",
		"* codex-mem/guides/Pruning.md: line 12",
		"Found 5 results",
		"notes.mdx",
		"codex-mem/Tomato Care.md",
		"",
	}, "\n")
	want := []string{"codex-mem/Tomato Care.md", "codex-mem/Compost.md", "mine/Kyoto.md", "inbox/clip.md", "codex-mem/guides/Pruning.md"}
	got := parseSearchOutput(out)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := parseSearchOutput(`["a/b.md","c.txt"]`); len(got) != 1 || got[0] != "a/b.md" {
		t.Fatalf("json list: %q", got)
	}
}

func TestExportObsidianCommandShape(t *testing.T) {
	r := &fakeRunner{evalOut: `=> {"notes":{}}`}
	if _, err := exportObsidian(context.Background(), r, "obsidian", "demo"); err != nil {
		t.Fatal(err)
	}
	call := r.calls[0]
	if call[0] != "obsidian" || call[1] != "vault=demo" || call[2] != "eval" || !strings.HasPrefix(call[3], "code=") {
		t.Fatalf("unexpected call %q", call[:3])
	}
	if strings.ContainsAny(call[3], "\n") || !strings.Contains(call[3], "getFirstLinkpathDest") {
		t.Fatalf("script must be one line and use the metadata cache: %q", call[3])
	}
	if strings.Contains(exportJS, "//") {
		t.Fatal("export.js must not contain line comments (it is flattened to one line)")
	}
}

func TestExportObsidianErrors(t *testing.T) {
	for name, r := range map[string]*fakeRunner{
		"runner error": {err: errors.New("boom")},
		"no json":      {evalOut: "app not running"},
		"wrong shape":  {evalOut: `{"x":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exportObsidian(context.Background(), r, "obsidian", "demo"); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestExportSrvReadsInBatches(t *testing.T) {
	f := &fakeSrv{notes: map[string]api.ReadResult{}}
	for i := 0; i < 45; i++ {
		m, r := note(fmt.Sprintf("codex-mem/n%02d.md", i), "codex-mem", nil)
		f.entries = append(f.entries, m)
		f.notes[m.Path] = r
	}
	exp, err := exportSrv(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.readSizes) != "[20 20 5]" || len(exp.Notes) != 45 {
		t.Fatalf("batches %v, notes %d", f.readSizes, len(exp.Notes))
	}
}

func TestCompareLinkClassification(t *testing.T) {
	res := buildResult(t)
	main := statOf(t, res, CatLinks, scopeMain)
	want := map[string]int{
		ClassSame: 3, ClassAmbiguous: 1, ClassOnlySrv: 1, ClassOnlyObsidian: 1,
		ClassDifferentTarget: 1, ClassMissingInSrv: 1, ClassMissingInObs: 1,
	}
	for k, v := range want {
		if main.ByClass[k] != v {
			t.Errorf("links/main class %s = %d, want %d (%v)", k, main.ByClass[k], v, main.ByClass)
		}
	}
	if main.Total != 9 || main.Same != 3 {
		t.Errorf("links/main total=%d same=%d", main.Total, main.Same)
	}
	if other := statOf(t, res, CatLinks, scopeOther); other.Total != 2 || other.Same != 2 {
		t.Errorf("links/other = %+v", other)
	}

	amb := findItem(t, res, CatLinks, ClassAmbiguous, "[[Kyoto]]")
	if amb.Obsidian != "mine/Kyoto.md" || !strings.Contains(amb.Detail, "candidate 2 of 2") {
		t.Errorf("ambiguous item: %+v", amb)
	}
	alias := findItem(t, res, CatLinks, ClassOnlySrv, "[[Humus]]")
	if !strings.Contains(alias.Detail, "alias") {
		t.Errorf("alias detail: %+v", alias)
	}
	findItem(t, res, CatLinks, ClassMissingInSrv, "[[diagram.png]]")
}

func TestCompareFrontmatterLinksListedSeparately(t *testing.T) {
	res := buildResult(t)
	if len(res.FrontmatterLinks) != 1 || res.FrontmatterLinks[0].Key != "related" || res.FrontmatterLinks[0].Dest != "codex-mem/Compost.md" {
		t.Fatalf("frontmatter links: %+v", res.FrontmatterLinks)
	}
}

func TestCompareBacklinksUnresolvedAndFiles(t *testing.T) {
	res := buildResult(t)
	if s := statOf(t, res, CatBacklinks, scopeMain); s.Total != 6 || s.Same != 1 {
		t.Errorf("backlinks/main = %+v", s)
	}
	b := findItem(t, res, CatBacklinks, "different", "mine/Kyoto.md")
	if len(b.OnlyObsidian) != 1 || b.OnlyObsidian[0] != "codex-mem/Tomato Care.md" || len(b.OnlyObsSrv) != 0 {
		t.Errorf("backlink item: %+v", b)
	}
	if s := statOf(t, res, CatUnresolved, scopeMain); s.Total != 3 || s.Same != 1 || s.ByClass["only-obsidian"] != 1 || s.ByClass["only-obs-srv"] != 1 {
		t.Errorf("unresolved/main = %+v", s)
	}
	if s := statOf(t, res, CatUnresolved, scopeOther); s.Total != 1 || s.Same != 1 {
		t.Errorf("unresolved/other = %+v", s)
	}
	if s := statOf(t, res, CatFiles, scopeMain); s.Total != 9 || s.Same != 7 {
		t.Errorf("files/main = %+v", s)
	}
	findItem(t, res, CatFiles, "only-obsidian", "codex-mem/Orphan.md")
	findItem(t, res, CatFiles, "only-obs-srv", "codex-mem/New.md")
}

func TestCompareTagsAndProperties(t *testing.T) {
	res := buildResult(t)
	// Tomato Care lacks the inline tag on the obs-srv side.
	tn := findItem(t, res, CatTagsNote, "different", "codex-mem/Tomato Care.md")
	if len(tn.OnlyObsidian) != 1 || tn.OnlyObsidian[0] != "watering" {
		t.Errorf("tags-per-note: %+v", tn)
	}
	if s := statOf(t, res, CatTagsNote, scopeMain); s.Same != s.Total-1 {
		t.Errorf("tags-per-note/main = %+v", s)
	}
	if s := statOf(t, res, CatTagsNote, scopeOther); s.Total != 1 || s.Same != 1 {
		t.Errorf("tags-per-note/other = %+v", s)
	}
	findItem(t, res, CatTagsTag, "different", "#watering")
	// Properties: 7 shared main notes x 4 fields; only Mulch's summary differs.
	p := statOf(t, res, CatProperties, scopeMain)
	if p.Total != 28 || p.Same != 27 {
		t.Errorf("properties/main = %+v", p)
	}
	pi := findItem(t, res, CatProperties, "different", "summary")
	if pi.Path != "codex-mem/Mulch.md" || pi.Obsidian != "Mulching basics" || pi.ObsSrv != "Mulch basics" {
		t.Errorf("property item: %+v", pi)
	}
}

func TestNormTagsAndFlatten(t *testing.T) {
	got := normTags("#Garden, veg", []any{"Soil", "#soil"}, nil, 7)
	if strings.Join(got, ",") != "7,garden,soil,veg" {
		t.Fatalf("got %v", got)
	}
}

func TestRunWritesReportAndSummary(t *testing.T) {
	raw, err := os.ReadFile("testdata/obsidian_export.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	qfile := filepath.Join(dir, "queries.txt")
	if err := os.WriteFile(qfile, []byte("tomato\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{evalOut: "=> " + string(raw), searches: map[string]string{
		"tomato": "=> codex-mem/Tomato Care.md\n- codex-mem/Compost.md (2)\n\"mine/Kyoto.md\"\n1. inbox/clip.md\ncodex-mem/guides/Pruning.md:3\n",
	}}
	out := filepath.Join(dir, "out")
	var stdout strings.Builder
	cfg := config{Vault: "demo", Bin: "obsidian", Queries: qfile, Spaces: []string{"codex-mem", "mine"}, Out: out}
	if err := run(context.Background(), cfg, r, fixtureSrv(), nil, &stdout); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "category") || !strings.Contains(stdout.String(), "search") {
		t.Errorf("stdout lacks the summary table:\n%s", stdout.String())
	}
	report, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Summary", "ambiguous-in-obs-srv", "candidate 2 of 2", "Frontmatter links", "codex-mem/guides/Pruning.md"} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report.md lacks %q", want)
		}
	}
	var res Result
	data, err := os.ReadFile(filepath.Join(out, "diff.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Search) != 1 {
		t.Fatalf("search results: %+v", res.Search)
	}
	q := res.Search[0]
	// inbox/clip.md is outside the compared spaces, so Obsidian's list has 4.
	if q.ObsidianCount != 4 || q.Both != 3 || q.Coverage != 0.75 || len(q.Misses) != 1 || q.Misses[0] != "codex-mem/guides/Pruning.md" {
		t.Errorf("query result: %+v", q)
	}
	if s := statOf(t, &res, CatSearch, scopeMain); s.Total != 4 || s.Same != 3 {
		t.Errorf("search/main = %+v", s)
	}
}

func TestRunReportsOperationalErrors(t *testing.T) {
	cfg := config{Vault: "demo", Bin: "obsidian", Spaces: []string{"mine"}, Out: t.TempDir()}
	if err := run(context.Background(), cfg, &fakeRunner{err: errors.New("no app")}, fixtureSrv(), nil, &strings.Builder{}); err == nil {
		t.Fatal("expected error when Obsidian cannot be run")
	}
}

func TestReportCapsItemsPerCategory(t *testing.T) {
	res := &Result{Spaces: []string{"mine"}, LintCounts: map[string]int{}}
	for i := 0; i < maxItemsPerCategory+25; i++ {
		res.Items = append(res.Items, Item{Category: CatLinks, Scope: scopeMain, Class: ClassOnlySrv, Path: fmt.Sprintf("mine/n%03d.md", i)})
	}
	var b strings.Builder
	writeReport(&b, res)
	if got := strings.Count(b.String(), "- [only-obs-srv-resolves]"); got != maxItemsPerCategory {
		t.Fatalf("report lists %d items, want %d", got, maxItemsPerCategory)
	}
}

func TestValidateConfig(t *testing.T) {
	ok := config{ObsURL: "http://x", TokenFile: "t", Vault: "v", Spaces: []string{"mine"}}
	if err := validate(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*config){
		"url":    func(c *config) { c.ObsURL = "" },
		"token":  func(c *config) { c.TokenFile = "" },
		"vault":  func(c *config) { c.Vault = "" },
		"spaces": func(c *config) { c.Spaces = nil },
	} {
		c := ok
		mod(&c)
		if validate(c) == nil {
			t.Errorf("missing %s accepted", name)
		}
	}
}

func TestFlattenRendersNumbersWithoutExponent(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"large integer", float64(1063001), "1063001"},
		{"negative integer", float64(-42), "-42"},
		{"fraction", 0.25, "0.25"},
		{"small fraction", 0.000001, "0.000001"},
		{"integer type", 7, "7"},
		{"string untouched", "1.5e3", "1.5e3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Join(flatten(tt.in), ","); got != tt.want {
				t.Errorf("flatten(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestCompareSearchSeparatesCappedQueries(t *testing.T) {
	c := newComparer(loadObsFixture(t), &srvExport{Notes: map[string]*srvNote{}}, []string{"mine"})
	paths := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("mine/n%02d.md", i)
		}
		return out
	}
	few := c.compareSearch("few", paths(3), paths(2))
	if few.Capped || few.Both != 2 || len(few.Misses) != 1 {
		t.Errorf("uncapped query: %+v", few)
	}
	full := c.compareSearch("full", paths(30), paths(10))
	if !full.Capped || full.Both != 10 || full.Coverage <= 0 {
		t.Errorf("capped query keeps its overlap as information: %+v", full)
	}
	c.finish()
	if s := statOf(t, c.res, CatSearch, scopeMain); s.Total != 3 || s.Same != 2 {
		t.Errorf("summary must only count the uncapped query: %+v", s)
	}
	var b strings.Builder
	c.res.Search = []QueryResult{few, full}
	writeReport(&b, c.res)
	if !strings.Contains(b.String(), "capped on both sides, ordering differs") || !strings.Contains(b.String(), "| full |") {
		t.Errorf("report lacks the capped section:\n%s", b.String())
	}
}

func TestClassifyCountsTieBreakResolvedLinks(t *testing.T) {
	c := &comparer{stats: map[string]*Stats{}, res: &Result{}}
	srvLink := func(resolved string) linkRec {
		return linkRec{SrvLink: api.Link{Raw: "[[_index]]", Resolution: api.ResolvedKind, Resolved: resolved,
			Candidates: []string{"a/_index.md", "b/_index.md"}}}
	}
	tests := []struct {
		name, obsDest, srvPath, class string
	}{
		{"same path", "a/_index.md", "a/_index.md", ClassSame},
		{"same path other case", "A/_Index.md", "a/_index.md", ClassSame},
		{"different path", "b/_index.md", "a/_index.md", ClassDifferentTarget},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			it := Item{Category: CatLinks, Scope: scopeMain, Path: "a/src.md"}
			c.classify(&it, "a/src.md", linkRec{Dest: tt.obsDest, Raw: "[[_index]]"}, srvLink(tt.srvPath))
			if it.Class != tt.class || !it.tieBreak {
				t.Errorf("class=%s tieBreak=%v, want %s true", it.Class, it.tieBreak, tt.class)
			}
			before := c.stat(CatLinks, scopeMain).ByClass[ClassTieBreak]
			c.record(it)
			if got := c.stat(CatLinks, scopeMain).ByClass[ClassTieBreak]; got != before+1 {
				t.Errorf("tie-break counter = %d, want %d", got, before+1)
			}
		})
	}
}
