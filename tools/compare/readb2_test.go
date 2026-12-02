package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// fakeB2 answers the word count, template and daily note calls of fakeSrv.
type fakeB2 struct {
	words     map[string][2]int // path -> words, characters
	templates []string
	contents  map[string]string // template name -> resolved content
	dailyPath string
	errs      map[string]error // by call: wordcount, templates, template-read, daily
}

func (f *fakeSrv) WordCount(_ context.Context, req api.WordCountRequest) (api.WordCountResponse, error) {
	if err := f.b2.errs["wordcount"]; err != nil {
		return api.WordCountResponse{}, err
	}
	w, ok := f.b2.words[req.Path]
	if !ok {
		return api.WordCountResponse{}, api.Errorf(api.CodeNotFound, "no such note %s", req.Path)
	}
	return api.WordCountResponse{Path: req.Path, Words: w[0], Characters: w[1]}, nil
}

func (f *fakeSrv) Templates(context.Context, api.TemplatesRequest) (api.TemplatesResponse, error) {
	if err := f.b2.errs["templates"]; err != nil {
		return api.TemplatesResponse{}, err
	}
	return api.TemplatesResponse{Templates: f.b2.templates}, nil
}

func (f *fakeSrv) TemplateRead(_ context.Context, req api.TemplateReadRequest) (api.TemplateReadResponse, error) {
	if err := f.b2.errs["template-read"]; err != nil {
		return api.TemplateReadResponse{}, err
	}
	if !req.Resolve || req.Title != "Compare" || req.Date != "" {
		return api.TemplateReadResponse{}, fmt.Errorf("unexpected request %+v", req)
	}
	return api.TemplateReadResponse{Name: req.Name, Content: f.b2.contents[req.Name]}, nil
}

func (f *fakeSrv) Daily(_ context.Context, req api.DailyRequest) (api.DailyResponse, error) {
	if err := f.b2.errs["daily"]; err != nil {
		return api.DailyResponse{}, err
	}
	return api.DailyResponse{Date: req.Date, Path: f.b2.dailyPath}, nil
}

func TestParseWordcount(t *testing.T) {
	tests := []struct {
		name, out    string
		words, chars int
		wantErr      bool
	}{
		{"two lines", "words: 12\ncharacters: 80\n", 12, 80, false},
		{"crlf and spaces", "words:  3\r\ncharacters:  17\r\n", 3, 17, false},
		{"reversed", "characters: 5\nwords: 1", 1, 5, false},
		{"missing characters", "words: 3\n", 0, 0, true},
		{"error text", "Error: file not found", 0, 0, true},
		{"empty", "", 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, c, err := parseWordcount(tt.out)
			if (err != nil) != tt.wantErr || w != tt.words || c != tt.chars {
				t.Errorf("parseWordcount = %d, %d, %v", w, c, err)
			}
		})
	}
}

func TestParseNameListAndDailyPath(t *testing.T) {
	got := parseNameList("Daily\r\n\n  Meeting notes  \nProject\n")
	if strings.Join(got, "|") != "Daily|Meeting notes|Project" {
		t.Errorf("names: %q", got)
	}
	if p, err := parseDailyPath("journal/2026-12-01.md\n"); err != nil || p != "journal/2026-12-01.md" {
		t.Errorf("daily path: %q, %v", p, err)
	}
	for _, bad := range []string{"", "a\nb"} {
		if _, err := parseDailyPath(bad); err == nil {
			t.Errorf("parseDailyPath(%q) accepted", bad)
		}
	}
}

func TestSameModuloMinute(t *testing.T) {
	tests := []struct {
		name, a, b string
		same, tol  bool
	}{
		{"equal", "a\nb", "a\nb", true, false},
		{"minute boundary", "created: 09:59\nx", "created: 10:00\nx", true, true},
		{"single digit hour", "at 9:59", "at 10:00", true, true},
		{"different text next to a time", "at 10:00 start", "at 10:01 stop", false, false},
		{"time on only one side", "at 10:00", "at noon", false, false},
		{"other line differs too", "10:00\nx", "10:01\ny", false, false},
		{"different line count", "a", "a\nb", false, false},
		{"not a time", "ratio 3:99", "ratio 4:99", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			same, tol := sameModuloMinute(tt.a, tt.b)
			if same != tt.same || tol != tt.tol {
				t.Errorf("sameModuloMinute = %v, %v", same, tol)
			}
		})
	}
}

func TestPickEverySpreadsDeterministically(t *testing.T) {
	var items []int
	for i := 0; i < 10; i++ {
		items = append(items, i)
	}
	tests := []struct {
		n    int
		want string
	}{
		{0, "0 1 2 3 4 5 6 7 8 9"},
		{20, "0 1 2 3 4 5 6 7 8 9"},
		{5, "0 2 4 6 8"},
		{3, "0 3 6"},
	}
	for _, tt := range tests {
		if got := fmt.Sprint(pickEvery(items, tt.n)); got != "["+tt.want+"]" {
			t.Errorf("pickEvery(n=%d) = %s", tt.n, got)
		}
	}
}

// b2Setup builds a comparer with two notes in space "garden" and a runner that
// plays the Obsidian CLI for the read-only batch-2 commands.
func b2Setup() (*comparer, *fakeRunner, *fakeSrv) {
	c := newTestComparer("garden")
	c.both = []notePair{{Path: "garden/A.md"}, {Path: "garden/B.md"}, {Path: "other/C.md"}}
	r := &fakeRunner{cmds: map[string]string{
		"wordcount path=garden/A.md":                       "words: 10\ncharacters: 60\n",
		"wordcount path=garden/B.md":                       "words: 4\ncharacters: 20\n",
		"templates":                                        "Daily\nProject\nOnly Obsidian\n",
		"template:read name=Daily resolve title=Compare":   "# Compare\nCreated 09:59\n",
		"template:read name=Project resolve title=Compare": "# Compare\nStatus: open\n",
		"daily:path":                                       "journal/2026-12-01.md\n",
	}}
	s := &fakeSrv{b2: fakeB2{
		words:     map[string][2]int{"garden/A.md": {10, 60}, "garden/B.md": {5, 20}},
		templates: []string{"Daily", "Project", "Only obs-srv"},
		contents:  map[string]string{"Daily": "# Compare\nCreated 10:00\n", "Project": "# Compare\nStatus: closed\n"},
		dailyPath: "journal/2026-12-01.md",
	}}
	return c, r, s
}

func TestCompareReadB2(t *testing.T) {
	old := now
	now = func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local) }
	defer func() { now = old }()

	c, r, s := b2Setup()
	if err := c.compareReadB2(context.Background(), config{Bin: "obsidian", Vault: "main"}, r, s); err != nil {
		t.Fatal(err)
	}
	c.finish()

	// Word counts: B differs in words only; the note outside the space is not compared.
	if st := statOf(t, c.res, CatWordcount, scopeMain); st.Total != 2 || st.Same != 1 || st.ByClass["different-words"] != 1 {
		t.Errorf("wordcount: %+v", st)
	}
	it := findItem(t, c.res, CatWordcount, "different-words", "garden/B.md")
	if it.Obsidian != "words 4, characters 20" || it.ObsSrv != "words 5, characters 20" {
		t.Errorf("wordcount item: %+v", it)
	}
	// Templates: Daily and Project on both sides, one name on each side only.
	if st := statOf(t, c.res, CatTemplates, scopeMain); st.Total != 4 || st.Same != 2 || st.ByClass[ClassOnlyObsidianItem] != 1 || st.ByClass[ClassOnlySrvItem] != 1 {
		t.Errorf("templates: %+v", st)
	}
	// Template contents: Daily differs only in a minute, Project really differs.
	if st := statOf(t, c.res, CatTemplateRead, scopeMain); st.Total != 2 || st.Same != 1 || st.ByClass["different"] != 1 {
		t.Errorf("template-read: %+v", st)
	}
	proj := findItem(t, c.res, CatTemplateRead, "different", "Project")
	if !strings.Contains(proj.Diff, "-Status: open") || !strings.Contains(proj.Diff, "+Status: closed") {
		t.Errorf("template diff:\n%s", proj.Diff)
	}
	var noted bool
	for _, n := range c.res.Notices {
		noted = noted || strings.HasPrefix(n, "template-read: 1 template(s) differed only in an HH:mm time")
	}
	if !noted {
		t.Errorf("minute-boundary notice missing: %q", c.res.Notices)
	}
	if st := statOf(t, c.res, CatDailyPath, scopeMain); st.Total != 1 || st.Same != 1 {
		t.Errorf("daily-path: %+v", st)
	}
}

func TestCompareReadB2SamplesWordcount(t *testing.T) {
	c := newTestComparer("garden")
	r := &fakeRunner{cmds: map[string]string{}, cmdErrs: map[string]error{}}
	s := &fakeSrv{b2: fakeB2{words: map[string][2]int{}, errs: map[string]error{"templates": errors.New("off"), "daily": errors.New("off")}}}
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("garden/N%02d.md", i)
		c.both = append(c.both, notePair{Path: p})
		r.cmds["wordcount path="+p] = "words: 1\ncharacters: 2"
		s.b2.words[p] = [2]int{1, 2}
	}
	cfg := config{Bin: "obsidian", Vault: "main", WordcountSamp: 4}
	if err := c.compareReadB2(context.Background(), cfg, r, s); err != nil {
		t.Fatal(err)
	}
	c.finish()
	// k = 10/4 = 2: N00, N02, N04, N06.
	if st := statOf(t, c.res, CatWordcount, scopeMain); st.Total != 4 || st.Same != 4 {
		t.Errorf("sampled wordcount: %+v", st)
	}
	cfg.WordcountSamp = 0
	c2 := newTestComparer("garden")
	c2.both = c.both
	if err := c2.compareWordcount(context.Background(), cfg, r, s); err != nil {
		t.Fatal(err)
	}
	c2.finish()
	if st := statOf(t, c2.res, CatWordcount, scopeMain); st.Total != 10 {
		t.Errorf("full wordcount: %+v", st)
	}
}

func TestCompareReadB2ReportsFailuresPerCategory(t *testing.T) {
	c, r, s := b2Setup()
	r.cmdErrs = map[string]error{"templates": errors.New("plugin off"), "daily:path": errors.New("no daily notes")}
	r.cmds["wordcount path=garden/A.md"] = "garbage"
	if err := c.compareReadB2(context.Background(), config{Bin: "obsidian", Vault: "main"}, r, s); err != nil {
		t.Fatal(err)
	}
	c.finish()
	cats := map[string]bool{}
	for _, e := range c.res.Errors {
		cats[e.Category] = true
	}
	if !cats[CatTemplates] || !cats[CatDailyPath] || cats[CatWordcount] {
		t.Errorf("errors: %+v", c.res.Errors)
	}
	if st := statOf(t, c.res, CatTemplates, scopeMain); st.Total != 0 {
		t.Errorf("a failed category keeps an empty row: %+v", st)
	}
	if got := classesOf(c.res, CatWordcount); got["error"] != 1 || got["different-words"] != 1 {
		t.Errorf("wordcount classes: %v", got)
	}
}

func TestCompareDailyPathDetectsDifference(t *testing.T) {
	c, r, s := b2Setup()
	s.b2.dailyPath = "journal/2026-12-01 Tue.md"
	if err := c.compareDailyPath(context.Background(), config{Bin: "obsidian", Vault: "main"}, r, s); err != nil {
		t.Fatal(err)
	}
	it := findItem(t, c.res, CatDailyPath, "different", "")
	if it.Obsidian != "journal/2026-12-01.md" || it.ObsSrv != "journal/2026-12-01 Tue.md" {
		t.Errorf("item: %+v", it)
	}
}

func TestCompareReadB2StopsOnCancel(t *testing.T) {
	c, r, s := b2Setup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.compareReadB2(ctx, config{Bin: "obsidian", Vault: "main"}, r, s); err == nil {
		t.Error("cancelled context must stop the comparison")
	}
}
