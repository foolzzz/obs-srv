package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// ---- escaping ----

// cliUnescape is what the Obsidian CLI does with a content argument.
func cliUnescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				continue
			}
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestCLIEscapeRoundTrips(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"plain", "hello", "hello"},
		{"newline", "a\nb\n", `a\nb\n`},
		{"tab", "a\tb", `a\tb`},
		{"backslash", `C:\dir`, `C:\\dir`},
		{"backslash before n", `a\nb`, `a\\nb`},
		{"crlf", "a\r\nb", `a\nb`},
		{"frontmatter", "---\ntags: [a]\n---\nBody\n", `---\ntags: [a]\n---\nBody\n`},
		{"unicode", "番茄\n", `番茄\n`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cliEscape(tt.in)
			if got != tt.want {
				t.Errorf("cliEscape = %q, want %q", got, tt.want)
			}
			if back := cliUnescape(got); back != strings.ReplaceAll(tt.in, "\r", "") {
				t.Errorf("round trip = %q", back)
			}
		})
	}
}

func TestTrimOneNLOnlyDropsOneLineBreak(t *testing.T) {
	for in, want := range map[string]string{"a\n": "a", "a\n\n": "a\n", "a": "a", "a\r\n": "a", "": ""} {
		if got := trimOneNL(in); got != want {
			t.Errorf("trimOneNL(%q) = %q, want %q", in, got, want)
		}
	}
}

// ---- a pair of fake copies ----

// editTuple describes an edit independently of the side that performs it, so
// that the fake copies change a note identically exactly when the Obsidian
// arguments and the obs-srv op mean the same thing.
func editTuple(kind, text, heading, name, value string, line int, status string) string {
	return fmt.Sprintf("[%s|text=%q|heading=%q|name=%q|value=%q|line=%d|status=%q]", kind, text, heading, name, value, line, status)
}

func srvValueText(v any) string {
	switch x := v.(type) {
	case string:
		return "text:" + x
	case int:
		return "number:" + strconv.Itoa(x)
	case bool:
		return "bool:" + strconv.FormatBool(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = fmt.Sprint(e)
		}
		return "list:" + strings.Join(parts, ", ")
	}
	return fmt.Sprintf("?%v", v)
}

func sha(s string) string { return "sha:" + s }

// world holds both copies and the behaviours tests want to bend.
type world struct {
	obsFiles, srvFiles map[string]string
	obsCalls           [][]string
	srvOps             []api.Op

	srvTweak      func(op api.Op) string // appended to the note after an op; "" = nothing
	obsFailOn     string                 // Obsidian command that fails
	srvFailOn     string                 // obs-srv op that fails
	dailyPath     string
	dailyTmplObs  string
	dailyTmplSrv  string
	obsBase       map[string]string // "path view" -> JSON
	srvBase       map[string]api.BaseQueryResponse
	deleteFails   bool
	srvReadFailOn string

	// Search simulation: the paths each side returns for a query.
	obsSearch, srvSearch func(query string) []string
	srvSearchReqs        []api.SearchRequest
}

func newWorld() *world {
	return &world{obsFiles: map[string]string{}, srvFiles: map[string]string{}, dailyPath: "journal/2026-12-01.md",
		obsBase: map[string]string{}, srvBase: map[string]api.BaseQueryResponse{}}
}

func (w *world) Run(_ context.Context, bin string, args ...string) (string, error) {
	w.obsCalls = append(w.obsCalls, append([]string{bin}, args...))
	if len(args) < 2 || !strings.HasPrefix(args[0], "vault=") {
		return "", fmt.Errorf("bad call %v", args)
	}
	cmd, kv := args[1], map[string]string{}
	for _, a := range args[2:] {
		k, v, _ := strings.Cut(a, "=")
		kv[k] = v
	}
	flag := func(n string) bool {
		for _, a := range args[2:] {
			if a == n {
				return true
			}
		}
		return false
	}
	if cmd == w.obsFailOn {
		return "", errors.New("obsidian refused " + cmd)
	}
	p := kv["path"]
	edit := func(tuple string) (string, error) {
		old, ok := w.obsFiles[p]
		if !ok {
			return "", fmt.Errorf("no such note %s", p)
		}
		w.obsFiles[p] = old + tuple + "\n"
		return "", nil
	}
	switch cmd {
	case "create":
		if _, ok := w.obsFiles[p]; ok && !flag("overwrite") {
			return "", errors.New("exists")
		}
		w.obsFiles[p] = cliUnescape(kv["content"])
		return "", nil
	case "read":
		c, ok := w.obsFiles[p]
		if !ok {
			return "", errors.New("not found")
		}
		return c, nil
	case "delete":
		if w.deleteFails {
			return "", errors.New("cannot delete")
		}
		if _, ok := w.obsFiles[p]; !ok || !flag("permanent") {
			return "", errors.New("not found")
		}
		delete(w.obsFiles, p)
		return "", nil
	case "prepend", "append":
		return edit(editTuple(cmd, cliUnescape(kv["content"]), kv["heading"], "", "", 0, ""))
	case "property:set":
		val := kv["type"] + ":" + cliUnescape(kv["value"])
		if kv["type"] == "checkbox" {
			val = "bool:" + kv["value"]
		}
		return edit(editTuple("prop_set", "", "", kv["name"], val, 0, ""))
	case "property:remove":
		return edit(editTuple("prop_rm", "", "", kv["name"], "", 0, ""))
	case "task":
		line, _ := strconv.Atoi(kv["line"])
		status := kv["status"]
		switch {
		case flag("done"):
			status = "x"
		case flag("todo"):
			status = " "
		}
		return edit(editTuple("task", "", "", "", "", line, status))
	case "daily:append":
		w.obsFiles[w.dailyPath] = w.dailyTmplObs + editTuple("append", cliUnescape(kv["content"]), "", "", "", 0, "") + "\n"
		return "", nil
	case "search":
		if w.obsSearch == nil {
			return "", errors.New("search not simulated")
		}
		b, _ := json.Marshal(w.obsSearch(kv["query"]))
		return string(b), nil
	case "base:query":
		out, ok := w.obsBase[p+" "+kv["view"]]
		if !ok {
			return "", errors.New("unknown view")
		}
		return out, nil
	}
	return "", fmt.Errorf("unexpected command %v", args)
}

func (w *world) Ls(context.Context, api.LsRequest) (api.LsResponse, error) {
	var out api.LsResponse
	for p := range w.srvFiles {
		out.Entries = append(out.Entries, api.NoteMeta{Path: p, Space: "scratch-space", IsNote: true})
	}
	return out, nil
}

func (w *world) Search(_ context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	w.srvSearchReqs = append(w.srvSearchReqs, req)
	if w.srvSearch == nil {
		return api.SearchResponse{}, errors.New("search not simulated")
	}
	var resp api.SearchResponse
	for _, p := range w.srvSearch(req.Query) {
		resp.Hits = append(resp.Hits, api.SearchHit{NoteMeta: api.NoteMeta{Path: p}})
	}
	resp.Total = len(resp.Hits)
	return resp, nil
}

func (w *world) Backlinks(context.Context, api.LinksRequest) (api.LinksResponse, error) {
	return api.LinksResponse{}, nil
}

func (w *world) Read(_ context.Context, req api.ReadRequest) (api.ReadResponse, error) {
	p := req.Paths[0]
	if p == w.srvReadFailOn {
		return api.ReadResponse{}, errors.New("boom")
	}
	c, ok := w.srvFiles[p]
	if !ok {
		return api.ReadResponse{}, api.Errorf(api.CodeNotFound, "file %q not found", p)
	}
	return api.ReadResponse{Results: []api.ReadResult{{NoteMeta: api.NoteMeta{Path: p, SHA256: sha(c)}, Content: c}}}, nil
}

func (w *world) Apply(_ context.Context, req api.ApplyRequest) (api.ApplyResponse, error) {
	for _, op := range req.Ops {
		w.srvOps = append(w.srvOps, op)
		if op.Op == w.srvFailOn {
			return api.ApplyResponse{}, errors.New("obs-srv refused " + op.Op)
		}
		old, exists := w.srvFiles[op.Path]
		needSHA := func() error {
			if !exists {
				return api.Errorf(api.CodeNotFound, "file %q not found", op.Path)
			}
			if op.SHA256 == nil || *op.SHA256 != sha(old) {
				return api.Errorf(api.CodeConflict, "sha mismatch")
			}
			return nil
		}
		switch op.Op {
		case api.OpWrite:
			if op.SHA256 == nil || (exists && *op.SHA256 != sha(old)) || (!exists && *op.SHA256 != "") {
				return api.ApplyResponse{}, api.Errorf(api.CodeConflict, "write precondition")
			}
			w.srvFiles[op.Path] = op.Content
		case api.OpRemove:
			if err := needSHA(); err != nil {
				return api.ApplyResponse{}, err
			}
			delete(w.srvFiles, op.Path)
		case api.OpAppend, api.OpPrepend:
			if !exists {
				return api.ApplyResponse{}, api.Errorf(api.CodeNotFound, "file %q not found", op.Path)
			}
			w.srvFiles[op.Path] = old + editTuple(op.Op, op.Text, op.Heading, "", "", 0, "") + "\n" + w.tweak(op)
		case api.OpPropSet:
			if err := needSHA(); err != nil {
				return api.ApplyResponse{}, err
			}
			w.srvFiles[op.Path] = old + editTuple("prop_set", "", "", op.Name, srvValueText(op.Value), 0, "") + "\n" + w.tweak(op)
		case api.OpPropRemove:
			if err := needSHA(); err != nil {
				return api.ApplyResponse{}, err
			}
			w.srvFiles[op.Path] = old + editTuple("prop_rm", "", "", op.Name, "", 0, "") + "\n" + w.tweak(op)
		case api.OpTask:
			if err := needSHA(); err != nil {
				return api.ApplyResponse{}, err
			}
			w.srvFiles[op.Path] = old + editTuple("task", "", "", "", "", op.Line, op.Status) + "\n" + w.tweak(op)
		default:
			return api.ApplyResponse{}, fmt.Errorf("unexpected op %q", op.Op)
		}
	}
	return api.ApplyResponse{}, nil
}

func (w *world) tweak(op api.Op) string {
	if w.srvTweak == nil {
		return ""
	}
	return w.srvTweak(op)
}

func (w *world) Daily(_ context.Context, req api.DailyRequest) (api.DailyResponse, error) {
	_, exists := w.srvFiles[w.dailyPath]
	return api.DailyResponse{Date: req.Date, Path: w.dailyPath, Exists: exists, Template: w.dailyTmplSrv}, nil
}

func (w *world) BaseQuery(_ context.Context, req api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	r, ok := w.srvBase[req.Path+" "+req.View]
	if !ok {
		return api.BaseQueryResponse{}, errors.New("unknown view")
	}
	return r, nil
}

func copyCfg(checks ...string) config {
	cfg := renameCfg()
	cfg.RenameCheck = 0
	cfg.CopyChecks = checks
	return cfg
}

func runCopyChecks(t *testing.T, w *world, cfg config) *comparer {
	t.Helper()
	copySettle, renameSettle = 0, 0
	c := newTestComparer("garden")
	if err := c.copyChecks(context.Background(), cfg, w, w); err != nil {
		t.Fatal(err)
	}
	c.finish()
	return c
}

// ---- the checks ----

func TestCopyChecksSameWhenBothSidesAgree(t *testing.T) {
	tests := []struct {
		check string
		cases int
	}{
		{"prepend", len(prependCases())},
		{"append-heading", len(appendHeadingCases())},
		{"property-set", len(propSetCases())},
		{"property-remove", len(propRemoveCases())},
		{"task", len(taskCases())},
	}
	for _, tt := range tests {
		t.Run(tt.check, func(t *testing.T) {
			w := newWorld()
			c := runCopyChecks(t, w, copyCfg(tt.check))
			st := statOf(t, c.res, copyCategory(tt.check), scopeMain)
			if st.Total != tt.cases || st.Same != tt.cases {
				t.Fatalf("%s: %+v, items %+v", tt.check, st, c.res.Items)
			}
			if len(c.res.Items) != 0 || len(c.res.Notices) != 0 {
				t.Errorf("unexpected items or notices: %+v %v", c.res.Items, c.res.Notices)
			}
			if len(w.obsFiles) != 0 || len(w.srvFiles) != 0 {
				t.Errorf("fixtures left behind: %v %v", w.obsFiles, w.srvFiles)
			}
		})
	}
}

func TestCopyChecksUseTheDocumentedObsidianCommands(t *testing.T) {
	w := newWorld()
	runCopyChecks(t, w, copyCfg("prepend", "append-heading", "property-set", "property-remove", "task"))
	var calls []string
	for _, c := range w.obsCalls {
		calls = append(calls, strings.Join(c[1:], " "))
	}
	all := strings.Join(calls, "\n")
	for _, want := range []string{
		"vault=scratch create path=compare-fixtures/prepend/frontmatter.md content=---\\ntitle: Tomato\\ntags: [garden]\\n---\\n# Tomato\\nBody line\\n overwrite",
		"vault=scratch prepend path=compare-fixtures/prepend/heading.md content=Check the soil first. heading=Watering",
		"vault=scratch prepend path=compare-fixtures/prepend/multiline.md content=First\\nSecond",
		"vault=scratch append path=compare-fixtures/append-heading/followed.md content=- two heading=Todo",
		"vault=scratch property:set path=compare-fixtures/property-set/replace-flow-list.md name=tags value=x, y type=list",
		"vault=scratch property:set path=compare-fixtures/property-set/checkbox.md name=reviewed value=true type=checkbox",
		"vault=scratch property:remove path=compare-fixtures/property-remove/middle.md name=b",
		"vault=scratch task path=compare-fixtures/task/done-star.md line=3 done",
		"vault=scratch task path=compare-fixtures/task/todo.md line=3 todo",
		"vault=scratch task path=compare-fixtures/task/status-dash.md line=2 status=/",
		"vault=scratch delete path=compare-fixtures/task/status-dash.md permanent",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing Obsidian call %q in\n%s", want, all)
		}
	}
	// obs-srv ops: prop_set maps checkbox to a bool and list to a split list.
	var sawBool, sawList bool
	for _, op := range w.srvOps {
		sawBool = sawBool || (op.Op == api.OpPropSet && op.Value == true)
		if v, ok := op.Value.([]any); ok && op.Op == api.OpPropSet && len(v) == 3 {
			sawList = true
		}
		if op.Op == api.OpRemove && !op.Force {
			t.Errorf("cleanup rm without force: %+v", op)
		}
	}
	if !sawBool || !sawList {
		t.Errorf("value mapping: bool=%v list=%v", sawBool, sawList)
	}
}

func TestCopyChecksDetectDifferences(t *testing.T) {
	w := newWorld()
	w.srvTweak = func(op api.Op) string {
		if op.Op == api.OpPrepend && op.Heading != "" {
			return "stray line from obs-srv\n"
		}
		return ""
	}
	c := runCopyChecks(t, w, copyCfg("prepend"))
	st := statOf(t, c.res, copyCategory("prepend"), scopeMain)
	want := len(prependCases())
	if st.Total != want || st.Same != want-2 || st.ByClass[ClassCopyDifferent] != 2 {
		t.Fatalf("stats %+v", st)
	}
	it := findItem(t, c.res, copyCategory("prepend"), ClassCopyDifferent, "compare-fixtures/prepend/heading.md")
	if !strings.Contains(it.Diff, "+stray line from obs-srv") || !strings.HasPrefix(it.Diff, "--- obsidian") {
		t.Errorf("diff:\n%s", it.Diff)
	}
	if it.Raw != "heading level 2" || it.Scope != scopeMain {
		t.Errorf("item: %+v", it)
	}
	var b strings.Builder
	writeReport(&b, c.res)
	if !strings.Contains(b.String(), "## Differences: copy-prepend (main)") || !strings.Contains(b.String(), "```diff") {
		t.Errorf("report lacks the copy-prepend differences:\n%s", b.String())
	}
}

func TestCopyChecksIgnoreOneTrailingNewlineOnly(t *testing.T) {
	w := newWorld()
	w.srvTweak = func(op api.Op) string {
		if op.Op == api.OpPropRemove && op.Name == "status" {
			return "\n" // an extra blank line is a real difference
		}
		return ""
	}
	c := runCopyChecks(t, w, copyCfg("property-remove"))
	if got := classesOf(c.res, copyCategory("property-remove")); got[ClassCopyDifferent] != 1 {
		t.Errorf("classes: %v", got)
	}
	// A single trailing line break on either side does not matter.
	e := &copyEnv{c: newTestComparer("garden"), cfg: copyCfg(), r: w, cp: w, created: map[string]bool{}}
	w.obsFiles["compare-fixtures/x.md"] = "same\n"
	w.srvFiles["compare-fixtures/x.md"] = "same"
	e.compareFile(context.Background(), "prepend", "compare-fixtures/x.md", "x", false)
	if got := classesOf(e.c.res, copyCategory("prepend")); len(got) != 0 {
		t.Errorf("a trailing line break was reported: %v", got)
	}
}

func TestCopyChecksContinueAfterOneSideFails(t *testing.T) {
	tests := []struct {
		name   string
		mod    func(*world)
		detail string
	}{
		{"Obsidian rejects the command", func(w *world) { w.obsFailOn = "prepend" }, "obsidian: obsidian refused prepend"},
		{"obs-srv rejects the op", func(w *world) { w.srvFailOn = api.OpPrepend }, "obs-srv: obs-srv refused prepend"},
		{"obs-srv cannot read a fixture back", func(w *world) { w.srvReadFailOn = "compare-fixtures/prepend/plain.md" }, "obs-srv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld()
			tt.mod(w)
			c := runCopyChecks(t, w, copyCfg("prepend"))
			st := statOf(t, c.res, copyCategory("prepend"), scopeMain)
			if st.ByClass[ClassCopyError] == 0 {
				t.Fatalf("no error recorded: %+v", st)
			}
			var found bool
			for _, it := range c.res.Items {
				found = found || (it.Class == ClassCopyError && strings.Contains(it.Detail, tt.detail))
			}
			if !found {
				t.Errorf("detail %q missing in %+v", tt.detail, c.res.Items)
			}
		})
	}
}

func TestCopyChecksReplaceLeftoverFixtures(t *testing.T) {
	w := newWorld()
	w.obsFiles["compare-fixtures/prepend/plain.md"] = "old\n"
	w.srvFiles["compare-fixtures/prepend/plain.md"] = "old\n"
	c := runCopyChecks(t, w, copyCfg("prepend"))
	if st := statOf(t, c.res, copyCategory("prepend"), scopeMain); st.Same != len(prependCases()) {
		t.Errorf("leftover fixture broke the check: %+v / %+v", st, c.res.Items)
	}
}

func TestCopyChecksKeepOrDeleteFixtures(t *testing.T) {
	w := newWorld()
	cfg := copyCfg("task")
	cfg.KeepFixtures = true
	runCopyChecks(t, w, cfg)
	if len(w.obsFiles) != len(taskCases()) || len(w.srvFiles) != len(taskCases()) {
		t.Errorf("--keep-fixtures: %d / %d notes left", len(w.obsFiles), len(w.srvFiles))
	}
	w2 := newWorld()
	w2.deleteFails = true
	c := runCopyChecks(t, w2, copyCfg("task"))
	var notice bool
	for _, n := range c.res.Notices {
		notice = notice || strings.Contains(n, "could not delete")
	}
	if !notice {
		t.Errorf("failed cleanup must be reported: %q", c.res.Notices)
	}
}

func TestCopyChecksRunInCanonicalOrderAndRenameNeedsCount(t *testing.T) {
	cfg := copyCfg("task", "rename", "prepend")
	if got := strings.Join(selectedChecks(cfg), ","); got != "rename,prepend,task" {
		t.Errorf("order: %s", got)
	}
	if got := strings.Join(selectedChecks(copyCfg()), ","); got != strings.Join(copyCheckNames, ",") {
		t.Errorf("default: %s", got)
	}
	c := runCopyChecks(t, newWorld(), copyCfg("rename"))
	var skipped bool
	for _, n := range c.res.Notices {
		skipped = skipped || strings.HasPrefix(n, "rename: skipped")
	}
	if !skipped {
		t.Errorf("rename without --rename-check must say it was skipped: %q", c.res.Notices)
	}
}

func TestCopyChecksRefuseUnsafeOrUnknownConfig(t *testing.T) {
	tests := []struct {
		name string
		mod  func(*config)
		want string
	}{
		{"same vault", func(c *config) { c.CopyVault = "main" }, "same vault"},
		{"same server", func(c *config) { c.CopyURL = "http://127.0.0.1:8080/" }, "same server"},
		{"unknown check", func(c *config) { c.CopyChecks = []string{"prepend", "nope"} }, `unknown copy check "nope"`},
		{"checks without a copy vault", func(c *config) { c.CopyVault = "" }, "--obsidian-copy-vault"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := copyCfg("prepend")
			cfg.TokenFile = "t"
			tt.mod(&cfg)
			if err := validate(cfg); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("validate: %v", err)
			}
			w := newWorld()
			c := newTestComparer("garden")
			if err := c.copyChecks(context.Background(), cfg, w, w); err == nil {
				t.Error("copyChecks accepted the configuration")
			}
			if len(w.obsCalls) != 0 || len(w.srvOps) != 0 {
				t.Errorf("nothing may be written: %v %v", w.obsCalls, w.srvOps)
			}
		})
	}
	// Only the copy flags together turn the checks on.
	off := renameCfg()
	off.RenameCheck, off.CopyVault, off.CopyURL = 0, "", ""
	off.TokenFile = "t"
	if copyModeOn(off) || validate(off) != nil {
		t.Error("copy checks must be off without any copy flag")
	}
	checksOnly := off
	checksOnly.CopyChecks = []string{"task"}
	if !copyModeOn(checksOnly) || validate(checksOnly) == nil {
		t.Error("--copy-checks alone must be refused for lack of a copy")
	}
}

func TestRunNeedsCopyClientForCopyChecks(t *testing.T) {
	cfg := copyCfg("task")
	cfg.Out = t.TempDir()
	if err := run(context.Background(), cfg, &fakeRunner{}, fixtureSrv(), nil, &strings.Builder{}); err == nil {
		t.Fatal("expected error")
	}
}

// ---- daily-append ----

func TestDailyAppend(t *testing.T) {
	tests := []struct {
		name      string
		mod       func(*world)
		wantClass string
		wantNote  bool
	}{
		{"same", func(w *world) { w.dailyTmplObs, w.dailyTmplSrv = "# Daily\n", "# Daily\n" }, ClassSame, false},
		{"no template", func(w *world) {}, ClassSame, false},
		{"existing notes are replaced", func(w *world) {
			w.obsFiles[w.dailyPath], w.srvFiles[w.dailyPath] = "old", "old"
		}, ClassSame, false},
		{"minute boundary in the template", func(w *world) {
			w.dailyTmplObs, w.dailyTmplSrv = "# Daily\nCreated 09:59\n", "# Daily\nCreated 10:00\n"
		}, ClassSame, true},
		{"different template", func(w *world) { w.dailyTmplObs, w.dailyTmplSrv = "# Daily\n", "# Day\n" }, ClassCopyDifferent, false},
		{"Obsidian fails", func(w *world) { w.obsFailOn = "daily:append" }, ClassCopyError, false},
		{"obs-srv fails", func(w *world) { w.srvFailOn = api.OpAppend }, ClassCopyError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld()
			tt.mod(w)
			c := runCopyChecks(t, w, copyCfg("daily-append"))
			st := statOf(t, c.res, copyCategory("daily-append"), scopeMain)
			if st.Total != 1 || st.ByClass[tt.wantClass] != 1 {
				t.Fatalf("stats %+v items %+v", st, c.res.Items)
			}
			var noted bool
			for _, n := range c.res.Notices {
				noted = noted || strings.Contains(n, "HH:mm")
			}
			if noted != tt.wantNote {
				t.Errorf("notice = %v: %q", noted, c.res.Notices)
			}
			if len(w.obsFiles) != 0 || len(w.srvFiles) != 0 {
				t.Errorf("daily note left behind: %v %v", w.obsFiles, w.srvFiles)
			}
		})
	}
}

func TestDailyAppendUsesTodayInTheToolsTimeZone(t *testing.T) {
	w := newWorld()
	var asked string
	d := &dailyRecorder{world: w, asked: &asked}
	copySettle = 0
	c := newTestComparer("garden")
	if err := c.copyChecks(context.Background(), copyCfg("daily-append"), w, d); err != nil {
		t.Fatal(err)
	}
	if asked != now().Format("2006-01-02") {
		t.Errorf("Daily asked for %q", asked)
	}
}

type dailyRecorder struct {
	*world
	asked *string
}

func (d *dailyRecorder) Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error) {
	*d.asked = req.Date
	return d.world.Daily(ctx, req)
}

// ---- bases ----

func TestParseBaseRows(t *testing.T) {
	tests := []struct {
		name, out string
		wantRows  int
		wantPath  string
		wantErr   bool
	}{
		{"array", `[{"path":"a.md","name":"a","price":"3"},{"path":"b.md","name":"b","price":null}]`, 2, "a.md", false},
		{"array with banner", "Query result:\n" + `[{"path":"a.md"}]`, 0, "", true},
		{"object with rows", `{"rows":[{"path":"a.md","x":"1"}]}`, 1, "a.md", false},
		{"object with results", `{"results":[]}`, 0, "", false},
		{"empty array", "[]", 0, "", false},
		{"no rows key", `{"count":3}`, 0, "", true},
		{"not json", "Error: no such base", 0, "", true},
		{"bad json", `[{"path":`, 0, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := parseBaseRows(tt.out)
			if (err != nil) != tt.wantErr || len(rows) != tt.wantRows || (tt.wantRows > 0 && rows[0].Path != tt.wantPath) {
				t.Errorf("rows %+v err %v", rows, err)
			}
		})
	}
}

func TestCellText(t *testing.T) {
	tests := []struct {
		in   any
		want string
		null bool
	}{
		{nil, "", true},
		{"x", "x", false},
		{true, "true", false},
		{1.5, "1.5", false},
		{float64(10), "10", false},
		{[]any{"a", "b"}, "a, b", false},
	}
	for _, tt := range tests {
		if got, null := cellText(tt.in); got != tt.want || null != tt.null {
			t.Errorf("cellText(%v) = %q, %v", tt.in, got, null)
		}
	}
}

func rowsJSON(rows ...string) string { return "[" + strings.Join(rows, ",") + "]" }

func srvRows(rows ...api.BaseRow) api.BaseQueryResponse { return api.BaseQueryResponse{Rows: rows} }

func seedBases(w *world) {
	base := "compare-fixtures/bases/"
	for _, bv := range baseViews {
		for _, v := range bv.Views {
			w.obsBase[base+bv.File+" "+v] = "[]"
			w.srvBase[base+bv.File+" "+v] = srvRows()
		}
	}
	w.obsBase[base+"main.base All"] = rowsJSON(
		`{"path":"compare-fixtures/bases/b.md","name":"b","price":"10","note":null}`,
		`{"path":"compare-fixtures/bases/a.md","name":"a","price":"3","note":"x"}`)
	w.srvBase[base+"main.base All"] = srvRows(
		api.BaseRow{Path: "compare-fixtures/bases/b.md", Values: map[string]any{"path": "compare-fixtures/bases/b.md", "name": "b", "price": "10", "note": nil}},
		api.BaseRow{Path: "compare-fixtures/bases/a.md", Values: map[string]any{"path": "compare-fixtures/bases/a.md", "name": "a", "price": "3", "note": "x"}})
}

func TestBasesCheckComparesEveryView(t *testing.T) {
	w := newWorld()
	seedBases(w)
	w.srvBase["compare-fixtures/bases/main.base Books"] = srvRows(
		api.BaseRow{Path: "compare-fixtures/bases/b.md", Values: map[string]any{"name": "b", "price": "10"}})
	c := runCopyChecks(t, w, copyCfg("bases"))
	st := statOf(t, c.res, copyCategory("bases"), scopeMain)
	// Four views over two bases; only Books differs (obs-srv has a row Obsidian lacks).
	if st.Total != 4 || st.Same != 3 || st.ByClass[ClassCopyDifferent] != 1 {
		t.Fatalf("stats %+v, items %+v", st, c.res.Items)
	}
	it := findItem(t, c.res, copyCategory("bases"), ClassCopyDifferent, "Books")
	if !strings.Contains(it.Diff, `+compare-fixtures/bases/b.md`) && !strings.Contains(it.Diff, `name="b"`) || it.Detail != "0 rows in Obsidian, 1 in obs-srv" {
		t.Errorf("item: %+v", it)
	}
	// Both fixture notes and both bases were written to both sides, then removed.
	var writes []string
	for _, op := range w.srvOps {
		if op.Op == api.OpWrite {
			writes = append(writes, op.Path)
		}
	}
	sort.Strings(writes)
	wantWrites := "compare-fixtures/bases/a.md,compare-fixtures/bases/b.md,compare-fixtures/bases/c.md,compare-fixtures/bases/cols.base,compare-fixtures/bases/d.md,compare-fixtures/bases/main.base"
	if strings.Join(writes, ",") != wantWrites {
		t.Errorf("fixture writes: %v", writes)
	}
	if len(w.obsFiles) != 0 || len(w.srvFiles) != 0 {
		t.Errorf("fixtures left behind: %v %v", w.obsFiles, w.srvFiles)
	}
}

func TestBasesCheckComparesValuesAndPaths(t *testing.T) {
	tests := []struct {
		name string
		obs  string
		srv  []api.BaseRow
		same bool
	}{
		{"null equals a missing key", `[{"path":"p.md","due":null}]`, []api.BaseRow{{Path: "p.md", Values: map[string]any{}}}, true},
		{"different value", `[{"path":"p.md","price":"3"}]`, []api.BaseRow{{Path: "p.md", Values: map[string]any{"price": "3.0"}}}, false},
		{"null against empty string", `[{"path":"p.md","status":null}]`, []api.BaseRow{{Path: "p.md", Values: map[string]any{"status": ""}}}, false},
		{"different path", `[{"path":"p.md"}]`, []api.BaseRow{{Path: "q.md", Values: map[string]any{}}}, false},
		{"different order", `[{"path":"a.md"},{"path":"b.md"}]`, []api.BaseRow{{Path: "b.md", Values: map[string]any{}}, {Path: "a.md", Values: map[string]any{}}}, false},
		{"extra column", `[{"path":"p.md"}]`, []api.BaseRow{{Path: "p.md", Values: map[string]any{"x": "1"}}}, false},
		{"no path key in Obsidian output", `[{"name":"a"}]`, []api.BaseRow{{Path: "a.md", Values: map[string]any{"name": "a"}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld()
			seedBases(w)
			const key = "compare-fixtures/bases/cols.base Cols"
			w.obsBase[key] = tt.obs
			w.srvBase[key] = srvRows(tt.srv...)
			c := runCopyChecks(t, w, copyCfg("bases"))
			var got string
			for _, it := range c.res.Items {
				if it.Raw == "Cols" {
					got = it.Class
				}
			}
			if (got == "") != tt.same {
				t.Errorf("same=%v, items %+v", tt.same, c.res.Items)
			}
		})
	}
}

func TestBasesCheckReportsQueryErrors(t *testing.T) {
	w := newWorld()
	seedBases(w)
	w.obsBase["compare-fixtures/bases/main.base Todo"] = "Error: view not found"
	delete(w.srvBase, "compare-fixtures/bases/cols.base Cols")
	c := runCopyChecks(t, w, copyCfg("bases"))
	if got := classesOf(c.res, copyCategory("bases")); got[ClassCopyError] != 2 {
		t.Errorf("classes: %v", got)
	}
}

func TestBaseFixturesParseAsDescribed(t *testing.T) {
	for _, f := range []string{"a.md", "b.md", "c.md", "d.md", "main.base", "cols.base"} {
		raw, err := basesFixtures.ReadFile("testdata/bases/" + f)
		if err != nil || len(raw) == 0 {
			t.Fatalf("%s: %v", f, err)
		}
	}
	d, _ := basesFixtures.ReadFile("testdata/bases/d.md")
	for _, want := range []string{"price: 7", "due: 2026-12-24", "flag: true", "list: [x, y]", "tags: [game, game/board]", "# D #inline"} {
		if !strings.Contains(string(d), want) {
			t.Errorf("d.md lacks %q", want)
		}
	}
	m, _ := basesFixtures.ReadFile("testdata/bases/main.base")
	for _, want := range []string{"double: price * 2", "displayName: Status", "name: All", "name: Books", "name: Todo", "type: cards", "limit: 1", "direction: DESC"} {
		if !strings.Contains(string(m), want) {
			t.Errorf("main.base lacks %q", want)
		}
	}
	cols, _ := basesFixtures.ReadFile("testdata/bases/cols.base")
	if strings.Contains(string(cols), "file.size") || !strings.Contains(string(cols), "- missing") {
		t.Errorf("cols.base:\n%s", cols)
	}
}

// splitRunner sends the commands for the copy vault to the copy's fake.
type splitRunner struct {
	main Runner
	copy *world
}

func (s splitRunner) Run(ctx context.Context, bin string, args ...string) (string, error) {
	if args[0] == "vault=scratch" {
		return s.copy.Run(ctx, bin, args...)
	}
	return s.main.Run(ctx, bin, args...)
}

func TestRunWritesReadAndCopyCheckResultsToTheReport(t *testing.T) {
	copySettle, renameSettle = 0, 0
	raw, err := os.ReadFile("testdata/obsidian_export.json")
	if err != nil {
		t.Fatal(err)
	}
	f := fixtureSrv()
	f.b2.errs = map[string]error{"templates": errors.New("off"), "daily": errors.New("off")}
	main := &fakeRunner{evalOut: "=> " + string(raw), cmds: map[string]string{}}
	w := newWorld()
	w.srvTweak = func(op api.Op) string {
		if op.Op == api.OpTask && op.Status == "/" {
			return "extra\n"
		}
		return ""
	}
	cfg := copyCfg("task")
	cfg.Spaces, cfg.Out = []string{"codex-mem", "mine"}, t.TempDir()
	cfg.ObsURL = "http://127.0.0.1:8080"
	var stdout strings.Builder
	if err := run(context.Background(), cfg, splitRunner{main, w}, f, w, &stdout); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"copy-task", "wordcount"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "copy-prepend") {
		t.Errorf("a check that did not run must not have a summary row:\n%s", stdout.String())
	}
	report, _ := os.ReadFile(filepath.Join(cfg.Out, "report.md"))
	for _, want := range []string{"## Differences: copy-task (main)", "templates: obsidian: ", "daily-path: obs-srv: off"} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report.md lacks %q", want)
		}
	}
}
