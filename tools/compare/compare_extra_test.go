package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// ---- fakes for the extra categories ----

type fakeExtra struct {
	orphans, orphansAll, deadends, deadendsAll []string
	aliases                                    []api.AliasEntry
	folders                                    []api.FolderInfo
	props                                      []api.PropertyInfo
	tasks                                      []api.Task
	truncated                                  bool
	outlines                                   map[string][]api.Heading
	errs                                       map[string]error // by category
}

func (f *fakeSrv) Outline(_ context.Context, req api.OutlineRequest) (api.OutlineResponse, error) {
	if err := f.extra.errs[CatOutline]; err != nil {
		return api.OutlineResponse{}, err
	}
	return api.OutlineResponse{Path: req.Path, Headings: f.extra.outlines[req.Path]}, nil
}

func (f *fakeSrv) Aliases(context.Context, api.AliasesRequest) (api.AliasesResponse, error) {
	return api.AliasesResponse{Aliases: f.extra.aliases}, f.extra.errs[CatAliases]
}

func (f *fakeSrv) Orphans(_ context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	if req.All {
		return api.PathsResponse{Paths: f.extra.orphansAll}, f.extra.errs[CatOrphansAll]
	}
	return api.PathsResponse{Paths: f.extra.orphans}, f.extra.errs[CatOrphans]
}

func (f *fakeSrv) Deadends(_ context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	if req.All {
		return api.PathsResponse{Paths: f.extra.deadendsAll}, f.extra.errs[CatDeadendsAll]
	}
	return api.PathsResponse{Paths: f.extra.deadends}, f.extra.errs[CatDeadends]
}

func (f *fakeSrv) Folders(context.Context, api.FoldersRequest) (api.FoldersResponse, error) {
	return api.FoldersResponse{Folders: f.extra.folders}, f.extra.errs[CatFolders]
}

func (f *fakeSrv) Properties(context.Context, api.PropertiesRequest) (api.PropertiesResponse, error) {
	return api.PropertiesResponse{Properties: f.extra.props}, f.extra.errs[CatPropNames]
}

func (f *fakeSrv) Tasks(context.Context, api.TasksRequest) (api.TasksResponse, error) {
	return api.TasksResponse{Tasks: f.extra.tasks, Total: len(f.extra.tasks), Truncated: f.extra.truncated}, f.extra.errs[CatTasks]
}

func newTestComparer(spaces ...string) *comparer {
	return &comparer{prefixes: spacePrefixes(spaces), stats: map[string]*Stats{}, res: &Result{Spaces: spaces}}
}

func classesOf(res *Result, cat string) map[string]int {
	out := map[string]int{}
	for _, it := range res.Items {
		if it.Category == cat {
			out[it.Class]++
		}
	}
	return out
}

// ---- parsers ----

func TestParsePathLinesAndFolders(t *testing.T) {
	out := "\n_templates\r\n/\ncodex-mem\n  codex-mem/agent  \n\ncodex-mem/topic/\n"
	if got := strings.Join(parsePathLines(out), "|"); got != "_templates|/|codex-mem|codex-mem/agent|codex-mem/topic/" {
		t.Errorf("path lines: %q", got)
	}
	if got := strings.Join(parseFolders(out), "|"); got != "_templates|codex-mem|codex-mem/agent|codex-mem/topic" {
		t.Errorf("folders must drop the root and trailing slashes: %q", got)
	}
	if got := parseFolders("/\n"); len(got) != 0 {
		t.Errorf("root only: %q", got)
	}
}

func TestParseAliasesVerbose(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		pairs     []obsAlias
		unparsed  []string
		wantPairs int
	}{
		{
			name:  "alias with spaces and punctuation",
			in:    "Tomato Plant\tgarden/Tomato Care.md\n[Draft] Compost Guide\tgarden/Compost.md\n~/plots\tgarden/Plots.md\n",
			pairs: []obsAlias{{"Tomato Plant", "garden/Tomato Care.md"}, {"[Draft] Compost Guide", "garden/Compost.md"}, {"~/plots", "garden/Plots.md"}},
		},
		{
			name:  "several paths on one line",
			in:    "Humus\tgarden/Compost.md, garden/Soil.md\nMulch\tgarden/Mulch.md\n",
			pairs: []obsAlias{{"Humus", "garden/Compost.md"}, {"Humus", "garden/Soil.md"}, {"Mulch", "garden/Mulch.md"}},
		},
		{
			name:  "path on a later line",
			in:    "Kyoto Trip\ngarden/Kyoto.md\nHumus\tgarden/Compost.md\n",
			pairs: []obsAlias{{"Kyoto Trip", "garden/Kyoto.md"}, {"Humus", "garden/Compost.md"}},
		},
		{
			name:     "lines that cannot be placed",
			in:       "orphan alias\nanother alias\nnotes/Lonely.md\n\ttrailing.md\nok\tgarden/Ok.md\n",
			pairs:    []obsAlias{{"another alias", "notes/Lonely.md"}, {"ok", "garden/Ok.md"}},
			unparsed: []string{"orphan alias", "\ttrailing.md"},
		},
		{name: "empty", in: "\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pairs, unparsed := parseAliasesVerbose(tt.in)
			if fmt.Sprint(pairs) != fmt.Sprint(tt.pairs) {
				t.Errorf("pairs %v, want %v", pairs, tt.pairs)
			}
			if fmt.Sprint(unparsed) != fmt.Sprint(tt.unparsed) {
				t.Errorf("unparsed %q, want %q", unparsed, tt.unparsed)
			}
		})
	}
}

func TestParseTasksTakesLineNumberAsString(t *testing.T) {
	out := `[
  {"status": " ", "text": "- [ ] water the beans", "file": "garden/Plan.md", "line": "17"},
  {"status": "x", "text": "  - [x] ~~prune~~", "file": "garden/Plan.md", "line": 25}
]`
	tasks, err := parseTasks(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []obsTask{
		{Status: " ", Text: "- [ ] water the beans", Path: "garden/Plan.md", Line: 17},
		{Status: "x", Text: "  - [x] ~~prune~~", Path: "garden/Plan.md", Line: 25},
	}
	if fmt.Sprint(tasks) != fmt.Sprint(want) {
		t.Errorf("tasks %+v, want %+v", tasks, want)
	}
	for name, bad := range map[string]string{
		"bad line":  `[{"status":" ","text":"x","file":"a.md","line":"seven"}]`,
		"not json":  `[{"status":`,
		"no array":  `No tasks found.`,
		"truncated": `[{"status":" "}`,
	} {
		if _, err := parseTasks(bad); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if tasks, err := parseTasks(""); err != nil || len(tasks) != 0 {
		t.Errorf("empty output: %v %v", tasks, err)
	}
}

func TestParseProperties(t *testing.T) {
	props, err := parseProperties(`[{"name":"aliases","type":"aliases","count":3},{"name":"due","type":"date","count":0}]`)
	if err != nil || len(props) != 2 || props[0].Type != "aliases" || props[0].Count != 3 {
		t.Fatalf("props %+v err %v", props, err)
	}
	if _, err := parseProperties(`[{"name":1}]`); err == nil {
		t.Error("wrong field type must fail")
	}
}

func TestNormTaskText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"- [ ] water the beans", "water the beans"},
		{"  - [x] done item  ", "done item"},
		{"\t* [/] half done", "half done"},
		{"> - [ ] quoted", "quoted"},
		{"> > + [ ] nested quote", "nested quote"},
		{"12. [ ] numbered", "numbered"},
		{"3) [x] paren numbered", "paren numbered"},
		{"- [ ] keeps [x] inside", "keeps [x] inside"},
		{"- [ ]", ""},
	}
	for _, tt := range tests {
		if got := normTaskText(tt.in); got != tt.want {
			t.Errorf("normTaskText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// ---- comparisons ----

func TestComparePathSetsByScope(t *testing.T) {
	c := newTestComparer("garden")
	c.comparePathSets(CatOrphans,
		[]string{"garden/A.md", "Garden/b.md", "other/c.md"},
		[]string{"garden/a.md", "garden/B.md", "garden/new.md", "other/d.md"}, c.fileScope)
	c.finish()
	main := statOf(t, c.res, CatOrphans, scopeMain)
	if main.Total != 3 || main.Same != 2 || main.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("orphans/main = %+v", main)
	}
	other := statOf(t, c.res, CatOrphans, scopeOther)
	if other.Total != 2 || other.Same != 0 || other.ByClass[ClassOnlyObsidianItem] != 1 || other.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("orphans/other = %+v", other)
	}
	findItem(t, c.res, CatOrphans, ClassOnlySrvItem, "garden/new.md")
}

func TestCompareFoldersScopesTheSpaceFolderItself(t *testing.T) {
	c := newTestComparer("garden")
	obs := parseFolders("/\ngarden\ngarden/beds\n_templates\n")
	c.comparePathSets(CatFolders, obs, []string{"garden", "garden/beds", "garden/extra"}, c.folderScope)
	c.finish()
	main := statOf(t, c.res, CatFolders, scopeMain)
	if main.Total != 3 || main.Same != 2 || main.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("folders/main = %+v", main)
	}
	if other := statOf(t, c.res, CatFolders, scopeOther); other.Total != 1 || other.ByClass[ClassOnlyObsidianItem] != 1 {
		t.Errorf("folders/other = %+v", other)
	}
}

func TestCompareAliasesMatchesAliasAndPath(t *testing.T) {
	c := newTestComparer("garden")
	c.compareAliases(
		[]obsAlias{{"Tomato Plant", "garden/Tomato Care.md"}, {"Humus", "garden/Compost.md"}, {"Only Obsidian", "garden/A.md"}},
		[]api.AliasEntry{{Alias: "Tomato Plant", Path: "Garden/tomato care.md"}, {Alias: "humus", Path: "garden/Compost.md"}, {Alias: "Only Srv", Path: "garden/B.md"}})
	c.finish()
	s := statOf(t, c.res, CatAliases, scopeMain)
	// The alias text is case-sensitive: "Humus" and "humus" are different aliases.
	if s.Total != 5 || s.Same != 1 || s.ByClass[ClassOnlyObsidianItem] != 2 || s.ByClass[ClassOnlySrvItem] != 2 {
		t.Errorf("aliases/main = %+v", s)
	}
}

func TestComparePropertyNamesIgnoresTypeNames(t *testing.T) {
	c := newTestComparer("garden")
	c.comparePropertyNames(
		[]obsProp{{"aliases", "aliases", 3}, {"Kind", "text", 5}, {"due", "date", 2}, {"cssclasses", "multitext", 0}},
		[]api.PropertyInfo{{Name: "aliases", Count: 3, Types: []string{"list"}}, {Name: "kind", Count: 4, Types: []string{"text"}}, {Name: "draft", Count: 1, Types: []string{"boolean"}}})
	c.finish()
	s := statOf(t, c.res, CatPropNames, scopeMain)
	// cssclasses has count 0 on the Obsidian side (registered by default, used by
	// no note) and is skipped.
	if s.Total != 4 || s.Same != 1 || s.ByClass[ClassDifferentCount] != 1 || s.ByClass[ClassOnlyObsidianItem] != 1 || s.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("property-names/main = %+v", s)
	}
	if it := findItem(t, c.res, CatPropNames, ClassDifferentCount, "Kind"); it.Obsidian != "5" || it.ObsSrv != "4" {
		t.Errorf("count item: %+v", it)
	}
	var found bool
	for _, row := range c.res.PropertyTypes {
		if row.Name == "aliases" {
			found = true
			if row.ObsidianType != "aliases" || strings.Join(row.SrvTypes, ",") != "list" {
				t.Errorf("types side by side: %+v", row)
			}
		}
	}
	if !found || len(c.res.PropertyTypes) != 4 {
		t.Errorf("property types: %+v", c.res.PropertyTypes)
	}
}

func TestCompareTasks(t *testing.T) {
	obs := []obsTask{
		{" ", "- [ ] water the beans", "garden/Plan.md", 3},
		{"x", "  > - [x] prune roses", "garden/Plan.md", 5},
		{" ", "- [ ] buy seeds", "garden/Plan.md", 7},
		{" ", "- [ ] mend fence", "garden/Plan.md", 9},
		{"/", "- [/] only here", "garden/Plan.md", 11},
		{" ", "- [ ] outside space", "other/Todo.md", 1},
	}
	srv := []api.Task{
		{Path: "garden/Plan.md", Line: 3, Status: " ", Text: "water the beans"},
		{Path: "garden/Plan.md", Line: 5, Status: "x", Done: true, Text: " prune roses "},
		{Path: "garden/Plan.md", Line: 7, Status: "x", Done: true, Text: "buy seeds"},
		{Path: "garden/Plan.md", Line: 9, Status: " ", Text: "mend the fence"},
		{Path: "garden/Plan.md", Line: 20, Status: " ", Text: "extra"},
	}
	c := newTestComparer("garden")
	c.compareTasks(obs, srv, false)
	c.finish()
	s := statOf(t, c.res, CatTasks, scopeMain)
	if s.Total != 6 || s.Same != 2 || s.ByClass[ClassDifferentStatus] != 1 || s.ByClass[ClassDifferentText] != 1 || s.ByClass[ClassOnlyObsidianItem] != 1 || s.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("tasks/main = %+v", s)
	}
	if it := findItem(t, c.res, CatTasks, ClassDifferentText, "garden/Plan.md"); it.Line != 9 || it.Obsidian != "mend fence" || it.ObsSrv != "mend the fence" {
		t.Errorf("text item: %+v", it)
	}
	if s := statOf(t, c.res, CatTasks, scopeOther); s.Total != 1 || s.ByClass[ClassOnlyObsidianItem] != 1 {
		t.Errorf("tasks/other = %+v", s)
	}
}

func TestCompareTasksLeavesOutTasksBeyondTruncation(t *testing.T) {
	obs := []obsTask{{" ", "- [ ] a", "a.md", 1}, {" ", "- [ ] b", "a.md", 2}, {" ", "- [ ] c", "b.md", 1}}
	srv := []api.Task{{Path: "a.md", Line: 1, Status: " ", Text: "a"}, {Path: "a.md", Line: 2, Status: " ", Text: "b"}}
	c := newTestComparer("a")
	c.compareTasks(obs, srv, true)
	c.finish()
	total := statOf(t, c.res, CatTasks, scopeMain).Total + statOf(t, c.res, CatTasks, scopeOther).Total
	if total != 2 || len(c.res.Items) != 0 || len(c.res.Notices) != 1 {
		t.Errorf("total %d items %+v notices %v", total, c.res.Items, c.res.Notices)
	}
}

func TestCompareOutlineEntries(t *testing.T) {
	e := func(level int, text string, line int) outlineEntry { return outlineEntry{level, text, line} }
	tests := []struct {
		name      string
		obs, srv  []outlineEntry
		wantEqual bool
		detail    string
	}{
		{"equal", []outlineEntry{e(1, "A", 3), e(2, "B", 9)}, []outlineEntry{e(1, "A", 3), e(2, "B", 9)}, true, ""},
		{"both empty", nil, nil, true, ""},
		{"line differs", []outlineEntry{e(1, "A", 3)}, []outlineEntry{e(1, "A", 4)}, false, "1 headings in Obsidian, 1 in obs-srv"},
		{"extra heading", []outlineEntry{e(1, "A", 3)}, []outlineEntry{e(1, "A", 3), e(2, "In code", 8)}, false, "1 headings in Obsidian, 2 in obs-srv"},
		{"order", []outlineEntry{e(1, "A", 3), e(2, "B", 9)}, []outlineEntry{e(2, "B", 9), e(1, "A", 3)}, false, "different order"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, _, _ := compareOutlineEntries(tt.obs, tt.srv)
			if (detail == "") != tt.wantEqual || !strings.Contains(detail, tt.detail) {
				t.Errorf("detail %q", detail)
			}
		})
	}
}

func TestCompareOutlinePerNote(t *testing.T) {
	obs := loadObsFixture(t)
	srvExp, err := exportSrv(context.Background(), fixtureSrv())
	if err != nil {
		t.Fatal(err)
	}
	c := newComparer(obs, srvExp, []string{"codex-mem", "mine"})
	tc := "codex-mem/Tomato Care.md"
	f := fixtureSrv()
	f.extra.outlines = map[string][]api.Heading{
		// Obsidian lines are 0-based (2, 15, 30), obs-srv's 1-based.
		tc: {{Level: 1, Text: "Tomato Care", Line: 3}, {Level: 2, Text: "Watering", Line: 16}, {Level: 2, Text: "Pruning", Line: 32}},
	}
	if err := c.compareOutline(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	c.finish()
	s := statOf(t, c.res, CatOutline, scopeMain)
	if s.Total != 7 || s.Same != 6 {
		t.Fatalf("outline/main = %+v", s)
	}
	it := findItem(t, c.res, CatOutline, ClassDifferentOutline, tc)
	if len(it.OnlyObsidian) != 1 || !strings.Contains(it.OnlyObsidian[0], `"Pruning" @31`) || !strings.Contains(it.OnlyObsSrv[0], "@32") {
		t.Errorf("outline item: %+v", it)
	}

	f.extra.errs = map[string]error{CatOutline: errors.New("boom")}
	c2 := newComparer(obs, srvExp, []string{"codex-mem", "mine"})
	_ = c2.compareOutline(context.Background(), f)
	if got := classesOf(c2.res, CatOutline)[ClassSrvError]; got != 8 {
		t.Errorf("srv errors = %d", got)
	}
}

func TestCompareExtrasReportsFailedCategoriesAndKeepsGoing(t *testing.T) {
	obs := loadObsFixture(t)
	srvExp, _ := exportSrv(context.Background(), fixtureSrv())
	c := newComparer(obs, srvExp, []string{"codex-mem", "mine"})
	f := fixtureSrv()
	f.extra.errs = map[string]error{CatFolders: errors.New("srv down")}
	f.extra.orphans = []string{"codex-mem/Orphan.md"}
	ox := &obsExtra{Errors: map[string]string{CatDeadends: "timed out after 30s"}, Orphans: []string{"codex-mem/Orphan.md"}}
	c.compareExtras(context.Background(), ox, collectSrvExtra(context.Background(), f), f)
	c.finish()
	got := map[string]string{}
	for _, e := range c.res.Errors {
		got[e.Category] += e.Error + ";"
	}
	if !strings.Contains(got[CatDeadends], "obsidian: timed out") || !strings.Contains(got[CatFolders], "obs-srv: srv down") {
		t.Errorf("errors: %v", got)
	}
	if s := statOf(t, c.res, CatOrphans, scopeMain); s.Total != 1 || s.Same != 1 {
		t.Errorf("orphans still compared: %+v", s)
	}
	if s := statOf(t, c.res, CatFolders, scopeMain); s.Total != 0 {
		t.Errorf("failed category must not count: %+v", s)
	}
}

// ---- search recall ----

func TestSearchRecallRule(t *testing.T) {
	paths := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s/n%03d.md", prefix, i)
		}
		return out
	}
	tests := []struct {
		name       string
		obs, srv   []string
		rawCut     bool
		wantOver   bool
		wantBoth   int
		wantRecall float64
	}{
		{"full recall", paths("garden", 40), paths("garden", 200), false, false, 40, 1},
		{"partial recall", paths("garden", 40), paths("garden", 30), false, false, 30, 0.75},
		{"exactly 200", paths("garden", 200), paths("garden", 200), false, false, 200, 1},
		{"201 listed separately", paths("garden", 201), paths("garden", 200), false, true, 0, -1},
		{"raw list cut at the limit", paths("garden", 10), paths("garden", 10), true, true, 0, -1},
		{"nothing from obsidian", nil, paths("garden", 5), false, false, 0, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestComparer("garden")
			qr := QueryResult{Query: "q"}
			c.addRecall(&qr, tt.obs, tt.srv, 321, tt.rawCut)
			c.finish()
			if qr.Over200 != tt.wantOver || qr.RecallBoth != tt.wantBoth || qr.Recall != tt.wantRecall || qr.SrvTotal != 321 {
				t.Errorf("%+v", qr)
			}
			s := statOf(t, c.res, CatSearchRecall, scopeMain)
			wantTotal := len(tt.obs)
			if tt.wantOver {
				wantTotal = 0
			}
			if s.Total != wantTotal || s.Same != tt.wantBoth {
				t.Errorf("summary %+v, want total %d same %d", s, wantTotal, tt.wantBoth)
			}
		})
	}
}

type recordingSrv struct {
	*fakeSrv
	last api.SearchRequest
}

func (r *recordingSrv) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	r.last = req
	return r.fakeSrv.Search(ctx, req)
}

func TestSearchQueryUsesFullLimitsAndSpaceFilter(t *testing.T) {
	var obsLines []string
	for i := 0; i < 35; i++ {
		obsLines = append(obsLines, fmt.Sprintf("mine/n%02d.md", i))
	}
	raw, _ := json.Marshal(append(obsLines, "inbox/outside.md"))
	r := &fakeRunner{searches: map[string]string{"beans": string(raw)}}
	f := fixtureSrv()
	f.hits["beans"] = obsLines[:34] // 34 of 35 found, all within obs-srv's 200
	rs := &recordingSrv{fakeSrv: f}
	c := newTestComparer("mine")
	qr := searchQuery(context.Background(), c, r, rs, config{Bin: "obsidian", Vault: "demo", Spaces: []string{"mine"}}, "beans")

	call := strings.Join(r.calls[0], " ")
	if !strings.Contains(call, "limit=1000 format=json") {
		t.Errorf("obsidian call: %s", call)
	}
	if rs.last.Limit != 200 || strings.Join(rs.last.Spaces, ",") != "mine" {
		t.Errorf("obs-srv request: %+v", rs.last)
	}
	// 35 space hits: the ordering table is capped at 30 and informational; recall sees all 35.
	if !qr.Capped || qr.Both != 30 {
		t.Errorf("ordering comparison: %+v", qr)
	}
	if qr.Over200 || qr.RecallObsidian != 35 || qr.RecallBoth != 34 || len(qr.RecallMisses) != 1 || qr.RecallMisses[0] != "mine/n34.md" {
		t.Errorf("recall: %+v", qr)
	}
	c.finish()
	if s := statOf(t, c.res, CatSearch, scopeMain); s.Total != 0 {
		t.Errorf("capped query must stay out of the search summary: %+v", s)
	}
	if s := statOf(t, c.res, CatSearchRecall, scopeMain); s.Total != 35 || s.Same != 34 {
		t.Errorf("search-recall/main = %+v", s)
	}
}

// ---- runner timeout ----

func TestExecRunnerKillsHungCommands(t *testing.T) {
	start := time.Now()
	_, err := execRunner{Timeout: 150 * time.Millisecond}.Run(context.Background(), "sleep", "30")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	out, err := execRunner{Timeout: 5 * time.Second}.Run(context.Background(), "echo", "hello")
	if err != nil || strings.TrimSpace(out) != "hello" {
		t.Errorf("quick command: %q %v", out, err)
	}
	if _, err := (execRunner{Timeout: time.Second}).Run(context.Background(), "false"); err == nil || strings.Contains(err.Error(), "timed out") {
		t.Errorf("plain failure must not be reported as a timeout: %v", err)
	}
}

// ---- diff ----

func TestUnifiedDiff(t *testing.T) {
	tests := []struct {
		name, a, b string
		want       []string
		wantNot    []string
	}{
		{"equal", "x\ny", "x\ny", nil, nil},
		{"changed line", "one\ntwo\nthree\nfour\nfive\nsix\nseven", "one\ntwo\nthree\nFOUR\nfive\nsix\nseven",
			[]string{"--- a", "+++ b", "@@ -2,5 +2,5 @@", "-four", "+FOUR", " three"}, []string{" one", " seven"}},
		{"added at end", "a\nb", "a\nb\nc", []string{"+c", " b"}, nil},
		{"removed everything", "a\nb", "", []string{"-a", "-b"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := unifiedDiff("a", "b", tt.a, tt.b)
			if tt.want == nil && got != "" {
				t.Fatalf("expected no diff, got %q", got)
			}
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("diff lacks %q:\n%s", w, got)
				}
			}
			for _, w := range tt.wantNot {
				if strings.Contains(got, "\n"+w+"\n") {
					t.Errorf("diff should not contain %q:\n%s", w, got)
				}
			}
		})
	}
	var a, b []string
	for i := 0; i < 100; i++ {
		a = append(a, fmt.Sprint("line", i))
		b = append(b, fmt.Sprint("changed", i))
	}
	if got := unifiedDiff("a", "b", strings.Join(a, "\n"), strings.Join(b, "\n")); !strings.HasSuffix(got, "... (diff truncated)") || strings.Count(got, "\n") > diffMaxOutput {
		t.Errorf("long diff must be truncated, got %d lines", strings.Count(got, "\n"))
	}
}

// ---- rename check ----

var wikilink = regexp.MustCompile(`\[\[([^\]|#]+)`)

// vaultSim is a tiny vault: notes by path with wikilinks resolved by file name.
type vaultSim struct {
	files map[string]string
}

func (v *vaultSim) resolve(name string) string {
	for p := range v.files {
		if strings.EqualFold(strings.TrimSuffix(path.Base(p), ".md"), name) {
			return p
		}
	}
	return ""
}

func (v *vaultSim) links(src string) []api.Link {
	var out []api.Link
	for _, m := range wikilink.FindAllStringSubmatch(v.files[src], -1) {
		l := api.Link{Source: src, Raw: m[0], Target: m[1], Resolution: api.UnresolvedKind}
		if p := v.resolve(m[1]); p != "" {
			l.Resolution, l.Resolved = api.ResolvedKind, p
		}
		out = append(out, l)
	}
	return out
}

// rename moves a file and rewrites links to it; keepAliasForm leaves
// [[Name|label]] links untouched, like a buggy implementation would.
func (v *vaultSim) rename(old, to string, keepAliasForm bool) {
	oldName := strings.TrimSuffix(path.Base(old), ".md")
	newName := strings.TrimSuffix(path.Base(to), ".md")
	content := v.files[old]
	delete(v.files, old)
	v.files[to] = content
	for p, c := range v.files {
		c = strings.ReplaceAll(c, "[["+oldName+"]]", "[["+newName+"]]")
		if !keepAliasForm {
			c = strings.ReplaceAll(c, "[["+oldName+"|", "[["+newName+"|")
		}
		v.files[p] = c
	}
}

func newGardenVault() *vaultSim {
	return &vaultSim{files: map[string]string{
		"garden/Compost.md":     "# Compost\n",
		"garden/Tomato Care.md": "# Tomato\nSee [[Compost]] and [[Compost|soil food]].\n",
		"garden/Mulch.md":       "Use [[Compost]] under mulch.\n",
		"garden/Beds/Raised.md": "Fill with [[Compost]].\nAlso [[Mulch]].\n",
		"garden/Solo.md":        "Only [[Mulch]] here.\n",
	}}
}

type fakeCopy struct {
	v             *vaultSim
	keepAliasForm bool
	applied       []api.ApplyRequest
	applyErr      error
	reads         int
}

func (f *fakeCopy) Ls(context.Context, api.LsRequest) (api.LsResponse, error) {
	var out api.LsResponse
	for p := range f.v.files {
		out.Entries = append(out.Entries, api.NoteMeta{Path: p, Space: strings.SplitN(p, "/", 2)[0], IsNote: true})
	}
	return out, nil
}

func (f *fakeCopy) Read(_ context.Context, req api.ReadRequest) (api.ReadResponse, error) {
	f.reads++
	var out api.ReadResponse
	for _, p := range req.Paths {
		c, ok := f.v.files[p]
		if !ok {
			return out, api.Errorf(api.CodeNotFound, "no such note %s", p)
		}
		out.Results = append(out.Results, api.ReadResult{NoteMeta: api.NoteMeta{Path: p, IsNote: true, SHA256: "sha-" + p}, Content: c, Outlinks: f.v.links(p)})
	}
	return out, nil
}

func (f *fakeCopy) Backlinks(_ context.Context, req api.LinksRequest) (api.LinksResponse, error) {
	resp := api.LinksResponse{Path: req.Path}
	for p := range f.v.files {
		for _, l := range f.v.links(p) {
			if l.Resolved == req.Path {
				resp.Links = append(resp.Links, l)
			}
		}
	}
	return resp, nil
}

func (f *fakeCopy) Daily(context.Context, api.DailyRequest) (api.DailyResponse, error) {
	return api.DailyResponse{}, errors.New("not used by the rename check")
}

func (f *fakeCopy) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{}, errors.New("not used by the rename check")
}

func (f *fakeCopy) BaseQuery(context.Context, api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	return api.BaseQueryResponse{}, errors.New("not used by the rename check")
}

func (f *fakeCopy) Apply(_ context.Context, req api.ApplyRequest) (api.ApplyResponse, error) {
	f.applied = append(f.applied, req)
	if f.applyErr != nil {
		return api.ApplyResponse{}, f.applyErr
	}
	for _, op := range req.Ops {
		f.v.rename(op.Path, op.To, f.keepAliasForm)
	}
	return api.ApplyResponse{}, nil
}

// moveRunner plays the Obsidian CLI on its own copy of the vault.
type moveRunner struct {
	v        *vaultSim
	moveErr  error
	calls    [][]string
	readFail string
}

func (m *moveRunner) Run(_ context.Context, bin string, args ...string) (string, error) {
	m.calls = append(m.calls, append([]string{bin}, args...))
	switch args[1] {
	case "move":
		if m.moveErr != nil {
			return "", m.moveErr
		}
		m.v.rename(strings.TrimPrefix(args[2], "path="), strings.TrimPrefix(args[3], "to="), false)
		return "", nil
	case "read":
		p := strings.TrimPrefix(args[2], "path=")
		if p == m.readFail {
			return "", errors.New("hung")
		}
		return m.v.files[p] + "\n", nil
	}
	return "", fmt.Errorf("unexpected command %v", args)
}

func renameCfg() config {
	return config{Bin: "obsidian", Vault: "main", ObsURL: "http://127.0.0.1:8080", Spaces: []string{"garden"},
		RenameCheck: 2, CopyVault: "scratch", CopyURL: "http://127.0.0.1:9090", CopyTokenFile: "t"}
}

func TestRenameCheckRefusesTheComparedVault(t *testing.T) {
	tests := []struct {
		name string
		mod  func(*config)
		want string
	}{
		{"same vault", func(c *config) { c.CopyVault = "main" }, "same vault"},
		{"same vault other case", func(c *config) { c.CopyVault = " MAIN " }, "same vault"},
		{"same server", func(c *config) { c.CopyURL = "http://127.0.0.1:8080/" }, "same server"},
		{"same server other case", func(c *config) { c.CopyURL = "HTTP://127.0.0.1:8080" }, "same server"},
		{"no copy vault", func(c *config) { c.CopyVault = "" }, "--obsidian-copy-vault"},
		{"no copy url", func(c *config) { c.CopyURL = "" }, "--copy-obs-url"},
		{"no copy token", func(c *config) { c.CopyTokenFile = "" }, "--copy-token-file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := renameCfg()
			cfg.TokenFile = "t"
			tt.mod(&cfg)
			if err := validate(cfg); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("validate: %v", err)
			}
			// The runner enforces the same rules even when called directly.
			c := newTestComparer("garden")
			r := &moveRunner{v: newGardenVault()}
			f := &fakeCopy{v: newGardenVault()}
			if err := c.renameCheck(context.Background(), cfg, r, f); err == nil {
				t.Error("renameCheck accepted the configuration")
			}
			if len(r.calls) != 0 || len(f.applied) != 0 {
				t.Errorf("nothing may be written: %v %v", r.calls, f.applied)
			}
		})
	}
	ok := renameCfg()
	ok.ObsURL, ok.TokenFile = "http://127.0.0.1:8080", "t"
	if err := validate(ok); err != nil {
		t.Errorf("valid rename config refused: %v", err)
	}
	off := renameCfg()
	off.RenameCheck, off.CopyVault, off.CopyURL = 0, "", ""
	off.TokenFile = "t"
	if err := validate(off); err != nil {
		t.Errorf("rename check off must not need the copy flags: %v", err)
	}
}

func TestPickRenameNotesIsDeterministicAndSpread(t *testing.T) {
	var results []api.ReadResult
	add := func(src string, targets ...string) {
		r := api.ReadResult{NoteMeta: api.NoteMeta{Path: src}}
		for _, tg := range targets {
			r.Outlinks = append(r.Outlinks, api.Link{Source: src, Resolution: api.ResolvedKind, Resolved: tg})
		}
		results = append(results, r)
	}
	// t00..t05 each have two sources; t06 is linked twice from one note, and self links do not count.
	var targets []string
	for i := 0; i < 7; i++ {
		tp := fmt.Sprintf("garden/t%02d.md", i)
		targets = append(targets, tp)
		add(tp, tp)
	}
	add("garden/s1.md", targets[:6]...)
	add("garden/s2.md", targets[:6]...)
	add("garden/s3.md", targets[6], targets[6])
	keep := func(string) bool { return true }

	got, cands := pickRenameNotes(results, 3, keep)
	if cands != 6 || strings.Join(got, ",") != "garden/t00.md,garden/t02.md,garden/t04.md" {
		t.Errorf("picked %v of %d candidates", got, cands)
	}
	again, _ := pickRenameNotes(results, 3, keep)
	if strings.Join(again, ",") != strings.Join(got, ",") {
		t.Error("selection is not deterministic")
	}
	if all, _ := pickRenameNotes(results, 50, keep); len(all) != 6 {
		t.Errorf("asking for more than exist: %v", all)
	}
	if none, _ := pickRenameNotes(results, 3, func(string) bool { return false }); len(none) != 0 {
		t.Errorf("filter ignored: %v", none)
	}
}

func TestRenameCheckComparesRewrittenSources(t *testing.T) {
	renameSettle = 0
	cfg := renameCfg()
	cfg.RenameCheck = 1
	r := &moveRunner{v: newGardenVault()}
	f := &fakeCopy{v: newGardenVault(), keepAliasForm: true}
	c := newTestComparer("garden")
	if err := c.renameCheck(context.Background(), cfg, r, f); err != nil {
		t.Fatal(err)
	}
	c.finish()

	rep := c.res.Rename
	// Compost has three sources, Mulch has two; picking one of two candidates takes the first.
	if rep.Candidates != 2 || len(rep.Notes) != 1 || rep.Notes[0].Old != "garden/Compost.md" || rep.Notes[0].New != "garden/Compost-renamed.md" || rep.Aborted != "" {
		t.Fatalf("report: %+v", rep)
	}
	if strings.Join(rep.Notes[0].Sources, ",") != "garden/Beds/Raised.md,garden/Mulch.md,garden/Tomato Care.md" {
		t.Errorf("sources: %v", rep.Notes[0].Sources)
	}
	want := []string{"obsidian", "vault=scratch", "move", "path=garden/Compost.md", "to=garden/Compost-renamed.md"}
	if fmt.Sprint(r.calls[0]) != fmt.Sprint(want) {
		t.Errorf("move call %v, want %v", r.calls[0], want)
	}
	if len(f.applied) != 1 || f.applied[0].Ops[0].Op != api.OpMove || f.applied[0].Ops[0].To != "garden/Compost-renamed.md" ||
		f.applied[0].Ops[0].SHA256 == nil || *f.applied[0].Ops[0].SHA256 != "sha-garden/Compost.md" {
		t.Errorf("apply: %+v", f.applied)
	}
	s := statOf(t, c.res, CatRename, scopeMain)
	if s.Total != 3 || s.Same != 2 || s.ByClass["different"] != 1 {
		t.Fatalf("rename/main = %+v", s)
	}
	it := findItem(t, c.res, CatRename, "different", "garden/Tomato Care.md")
	if !strings.Contains(it.Diff, "-See [[Compost-renamed]] and [[Compost-renamed|soil food]].") || !strings.Contains(it.Diff, "+See [[Compost-renamed]] and [[Compost|soil food]].") {
		t.Errorf("diff:\n%s", it.Diff)
	}
	var b strings.Builder
	writeReport(&b, c.res)
	for _, want := range []string{"## Rename check", "```diff", "Compost-renamed|soil food"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q", want)
		}
	}
}

func TestRenameCheckStopsWhenOneSideFails(t *testing.T) {
	renameSettle = 0
	tests := []struct {
		name       string
		runner     *moveRunner
		copy       *fakeCopy
		wantAbort  string
		wantApply  int
		wantSource int
	}{
		{"obsidian move fails", &moveRunner{v: newGardenVault(), moveErr: errors.New("timed out after 30s")}, &fakeCopy{v: newGardenVault()}, "Obsidian move", 0, 0},
		{"obs-srv mv fails", &moveRunner{v: newGardenVault()}, &fakeCopy{v: newGardenVault(), applyErr: errors.New("conflict")}, "obs-srv mv", 1, 0},
		{"read hangs", &moveRunner{v: newGardenVault(), readFail: "garden/Mulch.md"}, &fakeCopy{v: newGardenVault()}, "", 2, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := renameCfg()
			c := newTestComparer("garden")
			if err := c.renameCheck(context.Background(), cfg, tt.runner, tt.copy); err != nil {
				t.Fatal(err)
			}
			c.finish()
			if tt.wantAbort == "" && c.res.Rename.Aborted != "" || !strings.Contains(c.res.Rename.Aborted, tt.wantAbort) {
				t.Errorf("aborted %q, want %q", c.res.Rename.Aborted, tt.wantAbort)
			}
			if len(tt.copy.applied) != tt.wantApply {
				t.Errorf("applied %d times", len(tt.copy.applied))
			}
			if tt.wantAbort != "" && len(c.res.Errors) != 1 {
				t.Errorf("errors: %+v", c.res.Errors)
			}
			if s := statOf(t, c.res, CatRename, scopeMain); s.Total != tt.wantSource {
				t.Errorf("sources compared: %d, want %d", s.Total, tt.wantSource)
			}
		})
	}
	// A read error is reported on the source and does not hide the others.
	c := newTestComparer("garden")
	r := &moveRunner{v: newGardenVault(), readFail: "garden/Mulch.md"}
	cfg := renameCfg()
	cfg.RenameCheck = 1
	_ = c.renameCheck(context.Background(), cfg, r, &fakeCopy{v: newGardenVault()})
	c.finish()
	if got := classesOf(c.res, CatRename); got["read-error"] != 1 {
		t.Errorf("classes %v", got)
	}
}

func TestTrimNewlines(t *testing.T) {
	for in, want := range map[string]string{"a\n": "a", "a\n\n": "a", "a\r\n": "a", "a": "a", "a\nb\n": "a\nb", "": ""} {
		if got := trimNewlines(in); got != want {
			t.Errorf("trimNewlines(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenamedPathKeepsFolder(t *testing.T) {
	for in, want := range map[string]string{
		"garden/Compost.md":     "garden/Compost-renamed.md",
		"garden/Beds/Raised.md": "garden/Beds/Raised-renamed.md",
		"Top.md":                "Top-renamed.md",
		"garden/日本 庭.md":        "garden/日本 庭-renamed.md",
	} {
		if got := renamedPath(in); got != want {
			t.Errorf("renamedPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// ---- end to end ----

func TestRunComparesTheNewCategories(t *testing.T) {
	raw, err := os.ReadFile("testdata/obsidian_export.json")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{evalOut: "=> " + string(raw), cmds: map[string]string{
		"orphans":                "codex-mem/Orphan.md\nmine/trips/Kyoto.md\n",
		"orphans all":            "codex-mem/Orphan.md\ncodex-mem/diagram.png\n",
		"deadends":               "codex-mem/Compost.md\n",
		"deadends all":           "codex-mem/Compost.md\ncodex-mem/diagram.png\n",
		"aliases verbose":        "Tomatoes\tcodex-mem/Tomato Care.md\nHumus\tcodex-mem/Compost.md\nstray line\n",
		"folders":                "/\ncodex-mem\ncodex-mem/guides\nmine\n",
		"properties format=json": `[{"name":"kind","type":"text","count":3},{"name":"tags","type":"tags","count":4}]`,
		"tasks format=json":      `[{"status":" ","text":"- [ ] water","file":"codex-mem/Compost.md","line":"4"}]`,
	}, cmdErrs: map[string]error{"deadends": nil}}
	r.cmdErrs["deadends"] = errors.New("run obsidian: timed out after 30s")
	f := fixtureSrv()
	f.extra = fakeExtra{
		orphans:    []string{"codex-mem/Orphan.md"},
		orphansAll: []string{"codex-mem/Orphan.md", "codex-mem/diagram.png"},
		aliases:    []api.AliasEntry{{Alias: "Tomatoes", Path: "codex-mem/Tomato Care.md"}, {Alias: "Humus", Path: "codex-mem/Compost.md"}},
		folders:    []api.FolderInfo{{Path: "codex-mem"}, {Path: "codex-mem/guides"}, {Path: "mine"}, {Path: "mine/trips"}},
		props:      []api.PropertyInfo{{Name: "kind", Count: 3, Types: []string{"text"}}, {Name: "tags", Count: 3, Types: []string{"list"}}},
		tasks:      []api.Task{{Path: "codex-mem/Compost.md", Line: 4, Status: " ", Text: "water"}},
	}
	out := t.TempDir()
	var stdout strings.Builder
	cfg := config{Vault: "demo", Bin: "obsidian", Spaces: []string{"codex-mem", "mine"}, Out: out}
	if err := run(context.Background(), cfg, r, f, nil, &stdout); err != nil {
		t.Fatal(err)
	}
	for _, cat := range []string{CatOrphans, CatOrphansAll, CatDeadends, CatAliases, CatFolders, CatPropNames, CatTasks, CatOutline, CatSearchRecall, CatRename} {
		if !strings.Contains(stdout.String(), cat) {
			t.Errorf("summary table lacks %s:\n%s", cat, stdout.String())
		}
	}
	data, err := os.ReadFile(filepath.Join(out, "diff.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	if s := statOf(t, &res, CatOrphans, scopeMain); s.Total != 2 || s.Same != 1 {
		t.Errorf("orphans/main = %+v", s)
	}
	if s := statOf(t, &res, CatAliases, scopeMain); s.Total != 2 || s.Same != 2 {
		t.Errorf("aliases/main = %+v", s)
	}
	if len(res.AliasesUnparsed) != 1 || res.AliasesUnparsed[0] != "stray line" {
		t.Errorf("unparsed: %v", res.AliasesUnparsed)
	}
	if s := statOf(t, &res, CatFolders, scopeMain); s.Total != 4 || s.Same != 3 {
		t.Errorf("folders/main = %+v", s)
	}
	if s := statOf(t, &res, CatPropNames, scopeMain); s.Total != 2 || s.Same != 1 {
		t.Errorf("property-names/main = %+v", s)
	}
	if s := statOf(t, &res, CatTasks, scopeMain); s.Total != 1 || s.Same != 1 {
		t.Errorf("tasks/main = %+v", s)
	}
	var timedOut bool
	for _, e := range res.Errors {
		timedOut = timedOut || (e.Category == CatDeadends && strings.Contains(e.Error, "timed out"))
	}
	if !timedOut {
		t.Errorf("a timed-out command must be reported: %+v", res.Errors)
	}
	report, _ := os.ReadFile(filepath.Join(out, "report.md"))
	for _, want := range []string{"## Errors and notices", "## Property types", "## Unparsed alias lines", "stray line", "## Differences: orphans (main)"} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report.md lacks %q", want)
		}
	}
}

func TestRunRequiresCopyClientForRenameCheck(t *testing.T) {
	cfg := renameCfg()
	cfg.Out = t.TempDir()
	if err := run(context.Background(), cfg, &fakeRunner{}, fixtureSrv(), nil, &strings.Builder{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestCompareExtrasDropsNonMarkdownFromPlainOrphansAndDeadends(t *testing.T) {
	obs := loadObsFixture(t)
	srvExp, _ := exportSrv(context.Background(), fixtureSrv())
	c := newComparer(obs, srvExp, []string{"codex-mem", "mine"})
	f := fixtureSrv()
	f.extra.orphans = []string{"codex-mem/Orphan.md"}
	f.extra.orphansAll = []string{"codex-mem/Orphan.md"}
	ox := &obsExtra{
		Errors:     map[string]string{},
		Orphans:    []string{"codex-mem/Orphan.md", "codex-mem/diagram.png"},
		OrphansAll: []string{"codex-mem/Orphan.md", "codex-mem/diagram.png"},
		Deadends:   []string{"codex-mem/data.csv"},
	}
	c.compareExtras(context.Background(), ox, collectSrvExtra(context.Background(), f), f)
	c.finish()
	if s := statOf(t, c.res, CatOrphans, scopeMain); s.Total != 1 || s.Same != 1 {
		t.Errorf("orphans must ignore the png: %+v", s)
	}
	if s := statOf(t, c.res, CatOrphansAll, scopeMain); s.Total != 2 {
		t.Errorf("orphans-all stays unfiltered: %+v", s)
	}
	var orphanNotice, deadendNotice bool
	for _, n := range c.res.Notices {
		orphanNotice = orphanNotice || strings.HasPrefix(n, "orphans: 1 non-markdown")
		deadendNotice = deadendNotice || strings.HasPrefix(n, "deadends: 1 non-markdown")
	}
	if !orphanNotice || !deadendNotice {
		t.Errorf("notices: %q", c.res.Notices)
	}
}
