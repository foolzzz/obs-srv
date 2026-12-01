package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Copy checks write fictional fixture notes into both copies of the vault,
// perform the same operation through Obsidian and through obs-srv, and compare
// the resulting files byte for byte. They only ever touch the copies and only
// the folder fixtureRoot (plus today's daily note for daily-append).

// copyCheckNames lists the checks in the order they run.
var copyCheckNames = []string{"rename", "prepend", "append-heading", "property-set", "property-remove", "task", "daily-append", "bases", CatSearchSyntax}

// fixtureRoot is the vault folder that holds every fixture.
const fixtureRoot = "compare-fixtures"

// copySettle is the wait between an operation and reading its result back.
// Tests set it to zero.
var copySettle = time.Second

// cleanupTimeout bounds the cleanup, which runs even after the run was cancelled.
const cleanupTimeout = 2 * time.Minute

//go:embed testdata/bases/*
var basesFixtures embed.FS

func copyCategory(check string) string { return "copy-" + check }

// Classes of the copy checks besides "same".
const (
	ClassCopyDifferent = "different"
	ClassCopyError     = "error"
)

// cliEscape encodes text for a content= argument of the Obsidian CLI, which
// turns the two characters \n into a line break and \t into a tab.
func cliEscape(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.ReplaceAll(s, "\t", `\t`)
}

// trimOneNL drops at most one trailing line break; that is the only
// normalization applied before comparing file contents.
func trimOneNL(s string) string {
	return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// copyEnv carries what the checks share.
type copyEnv struct {
	c       *comparer
	cfg     config
	r       Runner
	cp      CopyAPI
	created map[string]bool // vault paths written by the checks, for cleanup
}

var copyFlags = map[string]bool{"allow_mine": true}

// obs runs an Obsidian command on the copy vault.
func (e *copyEnv) obs(ctx context.Context, args ...string) (string, error) {
	return e.r.Run(ctx, e.cfg.Bin, append([]string{"vault=" + e.cfg.CopyVault}, args...)...)
}

// srvRead returns a note's content and hash from the copy's obs-srv.
func (e *copyEnv) srvRead(ctx context.Context, p string) (content, sha string, err error) {
	rd, err := e.cp.Read(ctx, api.ReadRequest{Paths: []string{p}})
	if err != nil {
		return "", "", err
	}
	if len(rd.Results) != 1 {
		return "", "", errors.New("no result")
	}
	if rd.Results[0].Truncated {
		return "", "", errors.New("obs-srv truncated the content")
	}
	return rd.Results[0].Content, rd.Results[0].SHA256, nil
}

func (e *copyEnv) srvApply(ctx context.Context, reason string, ops ...api.Op) error {
	_, err := e.cp.Apply(ctx, api.ApplyRequest{Ops: ops, Reason: reason, Flags: copyFlags})
	return err
}

// writeBoth writes a fixture into both copies, replacing a leftover one.
func (e *copyEnv) writeBoth(ctx context.Context, p, content string) error {
	e.created[p] = true
	if _, err := e.obs(ctx, "create", "path="+p, "content="+cliEscape(content), "overwrite"); err != nil {
		return fmt.Errorf("obsidian create: %w", err)
	}
	sha := ""
	if _, old, err := e.srvRead(ctx, p); err == nil {
		sha = old
	} else if !api.IsCode(err, api.CodeNotFound) {
		return fmt.Errorf("obs-srv read: %w", err)
	}
	if err := e.srvApply(ctx, "copy check fixture", api.Op{Op: api.OpWrite, Path: p, Content: content, SHA256: &sha}); err != nil {
		return fmt.Errorf("obs-srv write: %w", err)
	}
	return nil
}

// record stores one compared fixture.
func (e *copyEnv) record(check, p, name string, class, detail, diff string) {
	e.c.record(Item{Category: copyCategory(check), Scope: scopeMain, Path: p, Raw: name, Class: class, Detail: detail, Diff: diff})
}

// compareFiles reads p back from both copies and records whether they match.
// With tolerateMinute, lines differing only in an HH:mm time count as same.
func (e *copyEnv) compareFile(ctx context.Context, check, p, name string, tolerateMinute bool) {
	obsText, oerr := e.obs(ctx, "read", "path="+p)
	srvText, _, serr := e.srvRead(ctx, p)
	if oerr != nil || serr != nil {
		e.record(check, p, name, ClassCopyError, fmt.Sprintf("read back: obsidian: %v; obs-srv: %v", oerr, serr), "")
		return
	}
	a, b := trimOneNL(obsText), trimOneNL(srvText)
	if a == b {
		e.record(check, p, name, ClassSame, "", "")
		return
	}
	if tolerateMinute {
		if same, tol := sameModuloMinute(a, b); same {
			if tol {
				e.c.res.Notices = append(e.c.res.Notices, fmt.Sprintf("%s: %s differed only in an HH:mm time (minute boundary) and was counted as same", copyCategory(check), p))
			}
			e.record(check, p, name, ClassSame, "", "")
			return
		}
	}
	e.record(check, p, name, ClassCopyDifferent, "content differs", unifiedDiff("obsidian", "obs-srv", a, b))
}

// copyCase is one operation on one fixture note.
type copyCase struct {
	Name    string
	File    string   // file name inside the check's fixture folder
	Fixture string   // initial content
	Obs     []string // Obsidian command and arguments; "{path}" is replaced by the fixture path
	Op      api.Op   // obs-srv operation; Path and SHA256 are filled in
}

func (cc copyCase) path(check string) string { return path.Join(fixtureRoot, check, cc.File) }

func (cc copyCase) obsArgs(p string) []string {
	out := make([]string, len(cc.Obs))
	for i, a := range cc.Obs {
		out[i] = strings.ReplaceAll(a, "{path}", p)
	}
	return out
}

// runCases writes the fixtures, applies each operation on both sides, waits
// once and compares every fixture. A failing case does not stop the others
// because each case owns its fixture.
func (e *copyEnv) runCases(ctx context.Context, check string, cases []copyCase) error {
	ready := make([]bool, len(cases))
	for i, cc := range cases {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := cc.path(check)
		if err := e.writeBoth(ctx, p, cc.Fixture); err != nil {
			e.record(check, p, cc.Name, ClassCopyError, err.Error(), "")
			continue
		}
		_, oerr := e.obs(ctx, cc.obsArgs(p)...)
		var serr error
		if _, sha, err := e.srvRead(ctx, p); err != nil {
			serr = err
		} else {
			op := cc.Op
			op.Path = p
			op.SHA256 = &sha
			serr = e.srvApply(ctx, "copy check "+check, op)
		}
		if oerr != nil || serr != nil {
			e.record(check, p, cc.Name, ClassCopyError, fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr), "")
			continue
		}
		ready[i] = true
	}
	if err := sleepCtx(ctx, copySettle); err != nil {
		return err
	}
	for i, cc := range cases {
		if !ready[i] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		e.compareFile(ctx, check, cc.path(check), cc.Name, false)
	}
	return nil
}

// ---- the checks ----

const (
	fmNote    = "---\ntitle: Tomato\ntags: [garden]\n---\n# Tomato\nBody line\n"
	plainNote = "# Basil\nBody line\n"
	herbs     = "# Herbs\n\nIntro text.\n\n## Watering\nWater daily.\n\n## Harvest\nPick leaves.\n"
	herbsFM   = "---\ntitle: Herbs\n---\n" + herbs
)

func prependCases() []copyCase {
	pre := func(name, file, fixture, text, heading string) copyCase {
		args := []string{"prepend", "path={path}", "content=" + cliEscape(text)}
		if heading != "" {
			args = append(args, "heading="+heading)
		}
		return copyCase{Name: name, File: file, Fixture: fixture, Obs: args, Op: api.Op{Op: api.OpPrepend, Text: text, Heading: heading}}
	}
	return []copyCase{
		pre("with frontmatter", "frontmatter.md", fmNote, "Intro line", ""),
		pre("without frontmatter", "plain.md", plainNote, "Intro line", ""),
		pre("multi-line text", "multiline.md", fmNote, "First\nSecond", ""),
		pre("heading level 2", "heading.md", herbs, "Check the soil first.", "Watering"),
		pre("heading level 2 with frontmatter", "heading-frontmatter.md", herbsFM, "Check the soil first.", "Watering"),
	}
}

func appendHeadingCases() []copyCase {
	app := func(name, file, fixture, text, heading string) copyCase {
		return copyCase{Name: name, File: file, Fixture: fixture,
			Obs: []string{"append", "path={path}", "content=" + cliEscape(text), "heading=" + heading},
			Op:  api.Op{Op: api.OpAppend, Text: text, Heading: heading}}
	}
	return []copyCase{
		app("section followed by another section", "followed.md", "# Plan\n\n## Todo\n- one\n\n## Done\n- x\n", "- two", "Todo"),
		app("last section with trailing blank lines", "trailing.md", "# Plan\n\n## Todo\n- one\n\n## Done\n- x\n\n\n", "- y", "Done"),
		app("several blank lines before the next section", "blanks.md", "# Plan\n\n## Todo\n- one\n\n\n\n## Done\n- x\n", "- two", "Todo"),
		app("section with a subsection", "subsection.md", "# Plan\n\n## Todo\n- one\n\n### Later\n- far\n\n## Done\n- x\n", "- two", "Todo"),
		app("no blank line before the next section", "tight.md", "## Todo\n- one\n## Done\n- x\n", "- two", "Todo"),
	}
}

func propSetCases() []copyCase {
	set := func(name, file, fixture, key, value, typ string, v any) copyCase {
		return copyCase{Name: name, File: file, Fixture: fixture,
			Obs: []string{"property:set", "path={path}", "name=" + key, "value=" + cliEscape(value), "type=" + typ},
			Op:  api.Op{Op: api.OpPropSet, Name: key, Value: v}}
	}
	return []copyCase{
		set("new key", "new-key.md", "---\ntitle: Tomato\n---\nBody\n", "rating", "5", "number", 5),
		set("replace scalar", "replace-scalar.md", "---\nstatus: draft\ntitle: Tomato\n---\nBody\n", "status", "done", "text", "done"),
		set("replace flow list", "replace-flow-list.md", "---\ntags: [a, b]\ntitle: Tomato\n---\nBody\n", "tags", "x, y", "list", []any{"x", "y"}),
		set("note without frontmatter", "no-frontmatter.md", "# Plain\nBody\n", "status", "new", "text", "new"),
		set("value needing quotes", "quotes.md", "---\ntitle: Tomato\n---\nBody\n", "note", "a: b", "text", "a: b"),
		set("new list", "new-list.md", "---\ntitle: Tomato\n---\nBody\n", "related", "one, two, three", "list", []any{"one", "two", "three"}),
		set("checkbox", "checkbox.md", "---\ntitle: Tomato\n---\nBody\n", "reviewed", "true", "checkbox", true),
		set("replace block list", "replace-block-list.md", "---\ntags:\n  - a\n  - b\nstatus: x\n---\nBody\n", "tags", "c", "list", []any{"c"}),
	}
}

func propRemoveCases() []copyCase {
	rm := func(name, file, fixture, key string) copyCase {
		return copyCase{Name: name, File: file, Fixture: fixture,
			Obs: []string{"property:remove", "path={path}", "name=" + key},
			Op:  api.Op{Op: api.OpPropRemove, Name: key}}
	}
	return []copyCase{
		rm("middle key", "middle.md", "---\na: 1\nb: 2\nc: 3\n---\nBody\n", "b"),
		rm("only key", "only.md", "---\nstatus: draft\n---\nBody\n", "status"),
		rm("block list key", "block-list.md", "---\ntags:\n  - a\n  - b\nstatus: x\n---\nBody\n", "tags"),
	}
}

const taskFixture = "# Tasks\n- [ ] one\n* [x] two\n1. [ ] three\n> - [ ] quoted\n"

func taskCases() []copyCase {
	tk := func(name, file string, line int, status string, obsArgs ...string) copyCase {
		args := append([]string{"task", "path={path}", "line=" + strconv.Itoa(line)}, obsArgs...)
		return copyCase{Name: name, File: file, Fixture: taskFixture, Obs: args,
			Op: api.Op{Op: api.OpTask, Line: line, Status: status}}
	}
	return []copyCase{
		tk("done on a dash item", "done-dash.md", 2, "x", "done"),
		tk("done on a star item", "done-star.md", 3, "x", "done"),
		tk("done on a numbered item", "done-numbered.md", 4, "x", "done"),
		tk("done on a blockquoted item", "done-quote.md", 5, "x", "done"),
		tk("todo on a done item", "todo.md", 3, " ", "todo"),
		tk("custom status on a dash item", "status-dash.md", 2, "/", "status=/"),
		tk("custom status on a numbered item", "status-numbered.md", 4, "/", "status=/"),
	}
}

// ---- daily-append ----

const dailyText = "Daily append probe"

// dailyAppend appends to today's daily note on both copies, starting from no
// note on either side.
func (e *copyEnv) dailyAppend(ctx context.Context) error {
	const check = "daily-append"
	day := now().Format("2006-01-02")
	d, err := e.cp.Daily(ctx, api.DailyRequest{Date: day})
	if err != nil {
		e.record(check, day, "daily note", ClassCopyError, "obs-srv daily: "+err.Error(), "")
		return nil
	}
	p := d.Path
	// Both copies must start without today's note.
	if _, rerr := e.obs(ctx, "read", "path="+p); rerr == nil {
		if _, err := e.obs(ctx, "delete", "path="+p, "permanent"); err != nil {
			e.record(check, p, "daily note", ClassCopyError, "obsidian delete of an existing note: "+err.Error(), "")
			return nil
		}
	}
	if _, sha, rerr := e.srvRead(ctx, p); rerr == nil {
		if err := e.srvApply(ctx, "copy check cleanup", api.Op{Op: api.OpRemove, Path: p, SHA256: &sha, Force: true}); err != nil {
			e.record(check, p, "daily note", ClassCopyError, "obs-srv rm of an existing note: "+err.Error(), "")
			return nil
		}
	} else if !api.IsCode(rerr, api.CodeNotFound) {
		e.record(check, p, "daily note", ClassCopyError, "obs-srv read: "+rerr.Error(), "")
		return nil
	}
	e.created[p] = true

	_, oerr := e.obs(ctx, "daily:append", "content="+cliEscape(dailyText))
	empty := ""
	serr := e.srvApply(ctx, "copy check daily note", api.Op{Op: api.OpWrite, Path: p, Content: d.Template, SHA256: &empty})
	if serr == nil {
		serr = e.srvApply(ctx, "copy check daily note", api.Op{Op: api.OpAppend, Path: p, Text: dailyText})
	}
	if oerr != nil || serr != nil {
		e.record(check, p, "daily note", ClassCopyError, fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr), "")
		return nil
	}
	if err := sleepCtx(ctx, copySettle); err != nil {
		return err
	}
	e.compareFile(ctx, check, p, "daily note", true)
	return nil
}

// ---- bases ----

// baseViews lists the views of the base fixtures.
var baseViews = []struct {
	File  string
	Views []string
}{
	{"main.base", []string{"All", "Books", "Todo"}},
	{"cols.base", []string{"Cols"}},
}

// cellText renders a base cell as Obsidian's base:query prints it. null is
// reported separately.
func cellText(v any) (text string, null bool) {
	switch x := v.(type) {
	case nil:
		return "", true
	case string:
		return x, false
	case bool:
		return strconv.FormatBool(x), false
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), false
	case json.Number:
		return x.String(), false
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i], _ = cellText(e)
		}
		return strings.Join(parts, ", "), false
	}
	return fmt.Sprint(v), false
}

// baseRow is one row in comparable form.
type baseRow struct {
	Path    string // "" when the side gives none
	Values  map[string]any
	HasPath bool
}

// parseBaseRows decodes the format=json output of base:query: a list of
// objects, or an object holding such a list under rows, results or data. The
// row path is the object's "path" value.
func parseBaseRows(out string) ([]baseRow, error) {
	raw := strings.TrimSpace(out)
	var list []map[string]any
	dec := func(b []byte, v any) error {
		d := json.NewDecoder(strings.NewReader(string(b)))
		d.UseNumber()
		return d.Decode(v)
	}
	if strings.HasPrefix(raw, "[") {
		if err := dec([]byte(raw), &list); err != nil {
			return nil, fmt.Errorf("decode base:query output: %w", err)
		}
	} else if obj, ok := braceSpan(raw); ok {
		var m map[string]json.RawMessage
		if err := dec(obj, &m); err != nil {
			return nil, fmt.Errorf("decode base:query output: %w", err)
		}
		found := false
		for _, k := range []string{"rows", "results", "data"} {
			if rm, ok := m[k]; ok {
				if err := dec(rm, &list); err != nil {
					return nil, fmt.Errorf("decode base:query %s: %w", k, err)
				}
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("base:query output has no rows")
		}
	} else {
		return nil, fmt.Errorf("unexpected base:query output %q", clip(raw, 120))
	}
	rows := make([]baseRow, len(list))
	for i, m := range list {
		rows[i] = baseRow{Values: m}
		if pv, ok := m["path"]; ok {
			rows[i].HasPath = true
			rows[i].Path, _ = cellText(pv)
		}
	}
	return rows, nil
}

// renderRows prints rows one per line with sorted keys. The path is printed
// first and left out of the values; a null value and a missing key render the
// same way.
func renderRows(rows []baseRow) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s |", r.Path)
		keys := make([]string, 0, len(r.Values))
		for k := range r.Values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if t, null := cellText(r.Values[k]); !null && k != "path" {
				fmt.Fprintf(&b, " %s=%q", k, t)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (e *copyEnv) bases(ctx context.Context) error {
	const check = "bases"
	var files []string
	entries, err := basesFixtures.ReadDir("testdata/bases")
	if err != nil {
		return err
	}
	for _, en := range entries {
		files = append(files, en.Name())
	}
	for _, f := range files {
		raw, err := basesFixtures.ReadFile("testdata/bases/" + f)
		if err != nil {
			return err
		}
		p := path.Join(fixtureRoot, check, f)
		if err := e.writeBoth(ctx, p, string(raw)); err != nil {
			e.record(check, p, "fixture", ClassCopyError, err.Error(), "")
			return nil
		}
	}
	// Obsidian indexes the new files asynchronously.
	if err := sleepCtx(ctx, copySettle); err != nil {
		return err
	}
	for _, b := range baseViews {
		bp := path.Join(fixtureRoot, check, b.File)
		for _, v := range b.Views {
			if err := ctx.Err(); err != nil {
				return err
			}
			e.compareBaseView(ctx, check, bp, v)
		}
	}
	return nil
}

func (e *copyEnv) compareBaseView(ctx context.Context, check, bp, view string) {
	out, oerr := e.obs(ctx, "base:query", "path="+bp, "view="+view, "format=json")
	var orows []baseRow
	if oerr == nil {
		orows, oerr = parseBaseRows(out)
	}
	resp, serr := e.cp.BaseQuery(ctx, api.BaseQueryRequest{Path: bp, View: view})
	if oerr != nil || serr != nil {
		e.record(check, bp, view, ClassCopyError, fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr), "")
		return
	}
	srows := make([]baseRow, len(resp.Rows))
	for i, r := range resp.Rows {
		srows[i] = baseRow{Values: r.Values}
		// Obsidian's rows only carry a path when the output has a path key.
		if i < len(orows) && orows[i].HasPath {
			srows[i].Path, srows[i].HasPath = r.Path, true
		}
	}
	a, b := renderRows(orows), renderRows(srows)
	if a == b {
		e.record(check, bp, view, ClassSame, "", "")
		return
	}
	e.record(check, bp, view, ClassCopyDifferent, fmt.Sprintf("%d rows in Obsidian, %d in obs-srv", len(orows), len(srows)), unifiedDiff("obsidian", "obs-srv", a, b))
}

// ---- driver ----

// selectedChecks returns the checks to run in canonical order.
func selectedChecks(cfg config) []string {
	if len(cfg.CopyChecks) == 0 {
		return copyCheckNames
	}
	var out []string
	for _, n := range copyCheckNames {
		if slices.Contains(cfg.CopyChecks, n) {
			out = append(out, n)
		}
	}
	return out
}

// copyChecks runs the selected checks on the copies, then removes the
// fixtures unless cfg.KeepFixtures is set. Problems inside a check are
// recorded in the report; a configuration problem or a cancelled context is
// returned.
func (c *comparer) copyChecks(ctx context.Context, cfg config, r Runner, cp CopyAPI) error {
	if err := checkRenameConfig(cfg); err != nil {
		return err
	}
	e := &copyEnv{c: c, cfg: cfg, r: r, cp: cp, created: map[string]bool{}}
	defer func() {
		if cfg.KeepFixtures {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		e.cleanup(cctx)
	}()
	for _, name := range selectedChecks(cfg) {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		switch name {
		case "rename":
			if cfg.RenameCheck > 0 {
				err = c.renameCheck(ctx, cfg, r, cp)
			} else {
				c.res.Notices = append(c.res.Notices, "rename: skipped, --rename-check is 0")
			}
		case "prepend":
			err = e.runCases(ctx, name, prependCases())
		case "append-heading":
			err = e.runCases(ctx, name, appendHeadingCases())
		case "property-set":
			err = e.runCases(ctx, name, propSetCases())
		case "property-remove":
			err = e.runCases(ctx, name, propRemoveCases())
		case "task":
			err = e.runCases(ctx, name, taskCases())
		case "daily-append":
			err = e.dailyAppend(ctx)
		case "bases":
			err = e.bases(ctx)
		case CatSearchSyntax:
			err = e.searchSyntax(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cleanup deletes every fixture the checks wrote from both copies. Failures
// become notices: the copies are scratch data anyway.
func (e *copyEnv) cleanup(ctx context.Context) {
	paths := make([]string, 0, len(e.created))
	for p := range e.created {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var failed []string
	for _, p := range paths {
		_, oerr := e.obs(ctx, "delete", "path="+p, "permanent")
		var serr error
		if _, sha, err := e.srvRead(ctx, p); err == nil {
			serr = e.srvApply(ctx, "copy check cleanup", api.Op{Op: api.OpRemove, Path: p, SHA256: &sha, Force: true})
		} else if !api.IsCode(err, api.CodeNotFound) {
			serr = err
		}
		if oerr != nil {
			// A fixture that was never created has nothing to delete.
			if _, rerr := e.obs(ctx, "read", "path="+p); rerr != nil {
				oerr = nil
			}
		}
		if oerr != nil || serr != nil {
			failed = append(failed, p)
		}
	}
	if len(failed) > 0 {
		e.c.res.Notices = append(e.c.res.Notices, fmt.Sprintf("copy checks: could not delete %d fixture(s) from the copies: %s", len(failed), strings.Join(failed, ", ")))
	}
}
