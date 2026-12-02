package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Categories added for the Obsidian-parity features.
const (
	CatOrphans      = "orphans"
	CatOrphansAll   = "orphans-all"
	CatDeadends     = "deadends"
	CatDeadendsAll  = "deadends-all"
	CatAliases      = "aliases"
	CatFolders      = "folders"
	CatPropNames    = "property-names"
	CatTasks        = "tasks"
	CatOutline      = "outline"
	CatSearchRecall = "search-recall"
	CatRename       = "rename"

	CatWordcount    = "wordcount"
	CatTemplates    = "templates"
	CatTemplateRead = "template-read"
	CatDailyPath    = "daily-path"
	// Copy checks use "copy-" + the check name, see copyCategory.
)

// Classes of the set-style comparisons.
const (
	ClassOnlyObsidianItem = "only-obsidian"
	ClassOnlySrvItem      = "only-obs-srv"
	ClassDifferentCount   = "different-count"
	ClassDifferentStatus  = "different-status"
	ClassDifferentText    = "different-text"
	ClassDifferentOutline = "different"
	ClassSrvError         = "obs-srv-error"
)

// CategoryError is a category that could not be compared.
type CategoryError struct {
	Category string `json:"category"`
	Error    string `json:"error"`
}

// PropTypeRow shows a property with Obsidian's type name next to the value
// types obs-srv observed. Type differences are information, not mismatches.
type PropTypeRow struct {
	Name          string   `json:"name"`
	ObsidianType  string   `json:"obsidian_type,omitempty"`
	ObsidianCount int      `json:"obsidian_count"`
	SrvTypes      []string `json:"obs_srv_types,omitempty"`
	SrvCount      int      `json:"obs_srv_count"`
}

// pathScope maps a listed path to its scope.
type pathScope func(string) string

// comparePathSets compares two path lists as case-insensitive sets.
func (c *comparer) comparePathSets(cat string, obs, srv []string, scopeOf pathScope) {
	o := map[string]string{}
	for _, p := range obs {
		o[strings.ToLower(p)] = p
	}
	s := map[string]string{}
	for _, p := range srv {
		s[strings.ToLower(p)] = p
	}
	for _, k := range sortedKeys(o) {
		p := o[k]
		it := Item{Category: cat, Scope: scopeOf(p), Path: p, Class: ClassSame}
		if _, ok := s[k]; !ok {
			it.Class, it.Detail = ClassOnlyObsidianItem, "listed by Obsidian, not by obs-srv"
		}
		c.record(it)
	}
	for _, k := range sortedKeys(s) {
		if _, ok := o[k]; ok {
			continue
		}
		p := s[k]
		c.record(Item{Category: cat, Scope: scopeOf(p), Path: p, Class: ClassOnlySrvItem, Detail: "listed by obs-srv, not by Obsidian"})
	}
}

func (c *comparer) fileScope(p string) string { return c.scope(p) }

// folderScope scopes a folder by its own path, so "codex-mem" itself counts as
// part of the space.
func (c *comparer) folderScope(p string) string { return c.scope(p + "/") }

func aliasKey(alias, path string) string { return alias + "\t" + strings.ToLower(path) }

func (c *comparer) compareAliases(obs []obsAlias, srv []api.AliasEntry) {
	o := map[string]obsAlias{}
	for _, a := range obs {
		o[aliasKey(a.Alias, a.Path)] = a
	}
	s := map[string]api.AliasEntry{}
	for _, a := range srv {
		s[aliasKey(a.Alias, a.Path)] = a
	}
	for _, k := range sortedKeys(o) {
		a := o[k]
		it := Item{Category: CatAliases, Scope: c.scope(a.Path), Path: a.Path, Raw: a.Alias, Class: ClassSame}
		if _, ok := s[k]; !ok {
			it.Class, it.Detail = ClassOnlyObsidianItem, "alias listed by Obsidian, not by obs-srv"
		}
		c.record(it)
	}
	for _, k := range sortedKeys(s) {
		if _, ok := o[k]; !ok {
			a := s[k]
			c.record(Item{Category: CatAliases, Scope: c.scope(a.Path), Path: a.Path, Raw: a.Alias, Class: ClassOnlySrvItem, Detail: "alias listed by obs-srv, not by Obsidian"})
		}
	}
}

// comparePropertyNames compares property names and note counts. Both sides count
// the whole vault, so the rows are reported under the main scope. Obsidian's
// type names differ from obs-srv's value types; they are listed side by side.
func (c *comparer) comparePropertyNames(obs []obsProp, srv []api.PropertyInfo) {
	o := map[string]obsProp{}
	for _, p := range obs {
		// Obsidian also lists properties it registers by default (such as
		// cssclasses) with a count of 0; no note uses them, so skip them.
		if p.Count == 0 {
			continue
		}
		o[strings.ToLower(p.Name)] = p
	}
	s := map[string]api.PropertyInfo{}
	for _, p := range srv {
		s[strings.ToLower(p.Name)] = p
	}
	names := map[string]bool{}
	for k := range o {
		names[k] = true
	}
	for k := range s {
		names[k] = true
	}
	for _, k := range sortedKeys(names) {
		op, inObs := o[k]
		sp, inSrv := s[k]
		row := PropTypeRow{Name: op.Name, ObsidianType: op.Type, ObsidianCount: op.Count, SrvTypes: sp.Types, SrvCount: sp.Count}
		if !inObs {
			row.Name = sp.Name
		}
		c.res.PropertyTypes = append(c.res.PropertyTypes, row)
		it := Item{Category: CatPropNames, Scope: scopeMain, Path: row.Name, Class: ClassSame}
		switch {
		case !inSrv:
			it.Class, it.Detail = ClassOnlyObsidianItem, fmt.Sprintf("count %d", op.Count)
		case !inObs:
			it.Class, it.Detail = ClassOnlySrvItem, fmt.Sprintf("count %d", sp.Count)
		case op.Count != sp.Count:
			it.Class = ClassDifferentCount
			it.Obsidian, it.ObsSrv = fmt.Sprint(op.Count), fmt.Sprint(sp.Count)
		}
		c.record(it)
	}
}

func taskKey(path string, line int) string { return fmt.Sprintf("%s:%d", strings.ToLower(path), line) }

// compareTasks matches tasks by (path, line). When obs-srv truncated its
// answer, Obsidian tasks sorting after the last obs-srv task are left out so
// that the cut-off does not count as missing tasks.
func (c *comparer) compareTasks(obs []obsTask, srv []api.Task, truncated bool) {
	if truncated && len(srv) > 0 {
		last := srv[len(srv)-1]
		kept := obs[:0:0]
		for _, t := range obs {
			if t.Path < last.Path || (t.Path == last.Path && t.Line <= last.Line) {
				kept = append(kept, t)
			}
		}
		c.res.Notices = append(c.res.Notices, fmt.Sprintf("tasks: obs-srv returned its maximum of %d tasks; Obsidian tasks after %s:%d are not compared", len(srv), last.Path, last.Line))
		obs = kept
	}
	o := map[string]obsTask{}
	for _, t := range obs {
		o[taskKey(t.Path, t.Line)] = t
	}
	s := map[string]api.Task{}
	for _, t := range srv {
		s[taskKey(t.Path, t.Line)] = t
	}
	for _, k := range sortedKeys(o) {
		ot := o[k]
		it := Item{Category: CatTasks, Scope: c.scope(ot.Path), Path: ot.Path, Line: ot.Line, Class: ClassSame}
		st, ok := s[k]
		if !ok {
			it.Class, it.Obsidian = ClassOnlyObsidianItem, ot.Text
			c.record(it)
			continue
		}
		oText, sText := normTaskText(ot.Text), strings.TrimSpace(st.Text)
		switch {
		case ot.Status != st.Status:
			it.Class = ClassDifferentStatus
			it.Obsidian, it.ObsSrv = fmt.Sprintf("[%s] %s", ot.Status, oText), fmt.Sprintf("[%s] %s", st.Status, sText)
		case oText != sText:
			it.Class = ClassDifferentText
			it.Obsidian, it.ObsSrv = oText, sText
		}
		c.record(it)
	}
	for _, k := range sortedKeys(s) {
		if _, ok := o[k]; !ok {
			st := s[k]
			c.record(Item{Category: CatTasks, Scope: c.scope(st.Path), Path: st.Path, Line: st.Line, Class: ClassOnlySrvItem, ObsSrv: st.Text})
		}
	}
}

// outlineEntry is one heading in a comparable form.
type outlineEntry struct {
	Level int
	Text  string
	Line  int // 1-based
}

func (e outlineEntry) String() string { return fmt.Sprintf("h%d %q @%d", e.Level, e.Text, e.Line) }

func obsOutline(hs []obsHeading) []outlineEntry {
	out := make([]outlineEntry, len(hs))
	for i, h := range hs {
		out[i] = outlineEntry{Level: h.Level, Text: strings.TrimSpace(h.Heading), Line: h.Line + 1}
	}
	return out
}

func srvOutline(hs []api.Heading) []outlineEntry {
	out := make([]outlineEntry, len(hs))
	for i, h := range hs {
		out[i] = outlineEntry{Level: h.Level, Text: strings.TrimSpace(h.Text), Line: h.Line}
	}
	return out
}

// compareOutlineEntries returns the first difference as text, or "" when the
// sequences are equal, plus the entries missing on each side.
func compareOutlineEntries(obs, srv []outlineEntry) (detail string, onlyObs, onlySrv []string) {
	if len(obs) == len(srv) {
		same := true
		for i := range obs {
			if obs[i] != srv[i] {
				same = false
				break
			}
		}
		if same {
			return "", nil, nil
		}
	}
	so, ss := map[string]bool{}, map[string]bool{}
	for _, e := range obs {
		so[e.String()] = true
	}
	for _, e := range srv {
		ss[e.String()] = true
	}
	for _, e := range obs {
		if !ss[e.String()] {
			onlyObs = append(onlyObs, e.String())
		}
	}
	for _, e := range srv {
		if !so[e.String()] {
			onlySrv = append(onlySrv, e.String())
		}
	}
	detail = fmt.Sprintf("%d headings in Obsidian, %d in obs-srv", len(obs), len(srv))
	if len(onlyObs) == 0 && len(onlySrv) == 0 {
		detail += "; same headings in a different order"
	}
	return detail, onlyObs, onlySrv
}

// compareOutline asks obs-srv for the outline of every note both sides know.
func (c *comparer) compareOutline(ctx context.Context, srv SrvAPI) error {
	for _, p := range c.both {
		if err := ctx.Err(); err != nil {
			return err
		}
		it := Item{Category: CatOutline, Scope: c.scope(p.Path), Path: p.Path, Class: ClassSame}
		resp, err := srv.Outline(ctx, api.OutlineRequest{Path: p.Path})
		if err != nil {
			it.Class, it.Detail = ClassSrvError, err.Error()
			c.record(it)
			continue
		}
		detail, onlyObs, onlySrv := compareOutlineEntries(obsOutline(p.Obs.Headings), srvOutline(resp.Headings))
		if detail != "" {
			it.Class, it.Detail, it.OnlyObsidian, it.OnlyObsSrv = ClassDifferentOutline, detail, onlyObs, onlySrv
		}
		c.record(it)
	}
	return nil
}

// markdownOnly drops non-.md paths from Obsidian's output. obs-srv lists
// markdown notes only, while Obsidian's `deadends` ignores its `all` flag and
// `orphans` also lists files with other extensions. The number dropped is
// reported in the notices.
func (c *comparer) markdownOnly(cat string, paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.HasSuffix(strings.ToLower(p), ".md") {
			out = append(out, p)
		}
	}
	if n := len(paths) - len(out); n > 0 {
		c.res.Notices = append(c.res.Notices, fmt.Sprintf("%s: %d non-markdown path(s) in Obsidian's output were dropped before comparing (obs-srv lists markdown notes only)", cat, n))
	}
	return out
}

// compareExtras runs the comparisons that need more than the metadata-cache
// export. A category that cannot be fetched is reported in Result.Errors and
// leaves an empty row in the summary.
func (c *comparer) compareExtras(ctx context.Context, ox *obsExtra, sx *srvExtra, srv SrvAPI) {
	failed := func(cat string) bool {
		oe, se := ox.Errors[cat], sx.Errors[cat]
		if oe != "" {
			c.res.Errors = append(c.res.Errors, CategoryError{Category: cat, Error: "obsidian: " + oe})
		}
		if se != "" {
			c.res.Errors = append(c.res.Errors, CategoryError{Category: cat, Error: "obs-srv: " + se})
		}
		return oe != "" || se != ""
	}
	if !failed(CatOrphans) {
		c.comparePathSets(CatOrphans, c.markdownOnly(CatOrphans, ox.Orphans), sx.Orphans, c.fileScope)
	}
	if !failed(CatOrphansAll) {
		c.comparePathSets(CatOrphansAll, ox.OrphansAll, sx.OrphansAll, c.fileScope)
	}
	if !failed(CatDeadends) {
		c.comparePathSets(CatDeadends, c.markdownOnly(CatDeadends, ox.Deadends), sx.Deadends, c.fileScope)
	}
	if !failed(CatDeadendsAll) {
		c.comparePathSets(CatDeadendsAll, ox.DeadendsAll, sx.DeadendsAll, c.fileScope)
	}
	if !failed(CatAliases) {
		c.res.AliasesUnparsed = append(c.res.AliasesUnparsed, ox.AliasesUnparsed...)
		c.compareAliases(ox.Aliases, sx.Aliases)
	}
	if !failed(CatFolders) {
		c.comparePathSets(CatFolders, ox.Folders, sx.Folders, c.folderScope)
	}
	if !failed(CatPropNames) {
		c.comparePropertyNames(ox.Properties, sx.Properties)
	}
	if !failed(CatTasks) {
		c.compareTasks(ox.Tasks, sx.Tasks, sx.TasksTruncated)
	}
	if err := c.compareOutline(ctx, srv); err != nil {
		c.res.Errors = append(c.res.Errors, CategoryError{Category: CatOutline, Error: err.Error()})
	}
}

// addRecall scores one query for full recall. obsPaths is Obsidian's list
// restricted to the compared spaces, srvPaths obs-srv's list (up to 200 hits).
// Queries with more than recallMax Obsidian paths, or whose raw Obsidian list
// may have been cut at its own limit, are flagged and not counted.
func (c *comparer) addRecall(qr *QueryResult, obsPaths, srvPaths []string, srvTotal int, obsRawCut bool) {
	qr.RecallObsidian = len(obsPaths)
	qr.RecallSrv = len(srvPaths)
	qr.SrvTotal = srvTotal
	qr.Recall = -1
	if len(obsPaths) > recallMax || obsRawCut {
		qr.Over200 = true
		return
	}
	srvSet := toSet(lowerAll(srvPaths))
	for _, p := range obsPaths {
		it := Item{Category: CatSearchRecall, Scope: c.scope(p), Path: p, Raw: qr.Query, Class: ClassSame}
		if srvSet[strings.ToLower(p)] {
			qr.RecallBoth++
		} else {
			qr.RecallMisses = append(qr.RecallMisses, p)
			it.Class, it.Detail = "missed-by-obs-srv", "found by Obsidian search, not in obs-srv's top 200"
		}
		c.record(it)
	}
	if len(obsPaths) > 0 {
		qr.Recall = float64(qr.RecallBoth) / float64(len(obsPaths))
	}
}

// recallMax is the most hits obs-srv returns for one search.
const recallMax = 200

// obsSearchLimit is the limit passed to Obsidian's search. A raw list of this
// size may be cut, so it cannot prove recall.
const obsSearchLimit = 1000
