package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Categories.
const (
	CatFiles      = "files"
	CatLinks      = "links"
	CatBacklinks  = "backlinks"
	CatUnresolved = "unresolved"
	CatTagsNote   = "tags-per-note"
	CatTagsTag    = "tags-per-tag"
	CatProperties = "properties"
	CatSearch     = "search"
)

// Link classifications.
const (
	ClassSame            = "same"
	ClassDifferentTarget = "different-target"
	ClassOnlyObsidian    = "only-obsidian-resolves"
	ClassOnlySrv         = "only-obs-srv-resolves"
	ClassAmbiguous       = "ambiguous-in-obs-srv"
	ClassMissingInSrv    = "missing-in-obs-srv"
	ClassMissingInObs    = "missing-in-obsidian"

	// ClassTieBreak is counted in addition to the main class of a link that
	// obs-srv resolved by choosing among several same-named files.
	ClassTieBreak = "resolved-by-tie-break"
)

const (
	scopeMain  = "main"
	scopeOther = "other"
)

// Item is one difference.
type Item struct {
	Category     string   `json:"category"`
	Scope        string   `json:"scope"`
	Class        string   `json:"class"`
	Path         string   `json:"path"`
	Line         int      `json:"line,omitempty"`
	Raw          string   `json:"raw,omitempty"`
	Obsidian     string   `json:"obsidian,omitempty"`
	ObsSrv       string   `json:"obs_srv,omitempty"`
	Candidates   []string `json:"candidates,omitempty"`
	Detail       string   `json:"detail,omitempty"`
	OnlyObsidian []string `json:"only_obsidian,omitempty"`
	OnlyObsSrv   []string `json:"only_obs_srv,omitempty"`
	Diff         string   `json:"diff,omitempty"` // short unified diff (rename check)

	tieBreak bool // counted under ClassTieBreak as well
}

// Stats is one row of the summary table.
type Stats struct {
	Category string         `json:"category"`
	Scope    string         `json:"scope"`
	Total    int            `json:"total"`
	Same     int            `json:"same"`
	ByClass  map[string]int `json:"by_class,omitempty"`
}

func (s Stats) Different() int { return s.Total - s.Same }

// Rate is Same/Total in percent, or -1 when there is nothing to compare.
func (s Stats) Rate() float64 {
	if s.Total == 0 {
		return -1
	}
	return 100 * float64(s.Same) / float64(s.Total)
}

// FMLink is a link written inside YAML properties (not indexed by obs-srv).
type FMLink struct {
	Path     string `json:"path"`
	Key      string `json:"key"`
	Original string `json:"original"`
	Dest     string `json:"obsidian_dest,omitempty"`
}

// QueryResult is the outcome of one search query.
type QueryResult struct {
	Query         string   `json:"query"`
	ObsidianCount int      `json:"obsidian_count"`
	SrvCount      int      `json:"obs_srv_count"`
	Both          int      `json:"both"`
	Coverage      float64  `json:"coverage"`         // -1 when Obsidian found nothing
	Capped        bool     `json:"capped,omitempty"` // Obsidian hit the result cap; ordering decides the overlap, so it is informational
	Misses        []string `json:"misses,omitempty"`
	Error         string   `json:"error,omitempty"`

	// Full recall: obs-srv's top 200 against all of Obsidian's hits in the
	// compared spaces. Recall is -1 when the query was not scored.
	RecallObsidian int      `json:"recall_obsidian"`
	RecallSrv      int      `json:"recall_obs_srv"`
	RecallBoth     int      `json:"recall_both"`
	Recall         float64  `json:"recall"`
	SrvTotal       int      `json:"obs_srv_total"` // matching notes in obs-srv before its limit
	Over200        bool     `json:"over_200,omitempty"`
	RecallMisses   []string `json:"recall_misses,omitempty"`
}

// Result is the full comparison, written as diff.json.
type Result struct {
	Spaces           []string       `json:"spaces"`
	Summary          []Stats        `json:"summary"`
	Items            []Item         `json:"items"`
	FrontmatterLinks []FMLink       `json:"frontmatter_links"`
	Search           []QueryResult  `json:"search,omitempty"`
	SearchSyntax     []SyntaxResult `json:"search_syntax,omitempty"`
	LintCounts       map[string]int `json:"obs_srv_lint_counts"`

	Errors          []CategoryError `json:"errors,omitempty"`  // categories that could not be compared
	Notices         []string        `json:"notices,omitempty"` // caveats that affect how to read a category
	AliasesUnparsed []string        `json:"aliases_unparsed,omitempty"`
	PropertyTypes   []PropTypeRow   `json:"property_types,omitempty"`
	Rename          *RenameReport   `json:"rename,omitempty"`
}

type comparer struct {
	prefixes []string
	obs      *obsExport
	srv      *srvExport
	res      *Result
	stats    map[string]*Stats
	both     []notePair // notes known to both sides
}

func spacePrefixes(spaces []string) []string {
	var out []string
	for _, z := range spaces {
		z = strings.Trim(strings.TrimSpace(z), "/")
		if z != "" {
			out = append(out, strings.ToLower(z)+"/")
		}
	}
	return out
}

func (c *comparer) scope(path string) string {
	lp := strings.ToLower(path)
	for _, p := range c.prefixes {
		if strings.HasPrefix(lp, p) {
			return scopeMain
		}
	}
	return scopeOther
}

func (c *comparer) stat(cat, scope string) *Stats {
	k := cat + "|" + scope
	s := c.stats[k]
	if s == nil {
		s = &Stats{Category: cat, Scope: scope, ByClass: map[string]int{}}
		c.stats[k] = s
	}
	return s
}

// record counts one compared unit and keeps an item when it differs.
func (c *comparer) record(it Item) {
	s := c.stat(it.Category, it.Scope)
	s.Total++
	s.ByClass[it.Class]++
	if it.tieBreak {
		s.ByClass[ClassTieBreak]++
	}
	if it.Class == ClassSame {
		s.Same++
		return
	}
	c.res.Items = append(c.res.Items, it)
}

// compare runs every category except search and finalizes the result.
func compare(obs *obsExport, srv *srvExport, spaces []string) *Result {
	c := newComparer(obs, srv, spaces)
	c.finish()
	return c.res
}

// newComparer runs every category except search; call finish when done adding.
func newComparer(obs *obsExport, srv *srvExport, spaces []string) *comparer {
	c := &comparer{prefixes: spacePrefixes(spaces), obs: obs, srv: srv, stats: map[string]*Stats{}}
	c.res = &Result{Spaces: spaces, LintCounts: map[string]int{
		"unresolved":             len(srv.Lint.Unresolved),
		"ambiguous":              len(srv.Lint.Ambiguous),
		"missing_fields":         len(srv.Lint.MissingFields),
		"stale_inbox":            len(srv.Lint.StaleInbox),
		"unregistered_generated": len(srv.Lint.UnregisteredGenerated),
		"external_commits":       len(srv.Lint.ExternalCommits),
	}}
	both := c.compareFiles()
	c.both = both
	c.compareLinks(both)
	c.compareBacklinks(both)
	c.compareUnresolved(both)
	c.compareTags(both)
	c.compareProperties(both)
	c.collectFrontmatterLinks()
	return c
}

func (c *comparer) finish() {
	c.res.Summary = nil
	for cat := range categoryOrder {
		if optionalCategories[cat] {
			continue
		}
		for _, sc := range []string{scopeMain, scopeOther} {
			c.stat(cat, sc)
		}
	}
	for _, s := range c.stats {
		c.res.Summary = append(c.res.Summary, *s)
	}
	sort.Slice(c.res.Summary, func(i, j int) bool {
		a, b := c.res.Summary[i], c.res.Summary[j]
		if categoryOrder[a.Category] != categoryOrder[b.Category] {
			return categoryOrder[a.Category] < categoryOrder[b.Category]
		}
		return a.Scope < b.Scope
	})
	sort.SliceStable(c.res.Items, func(i, j int) bool {
		a, b := c.res.Items[i], c.res.Items[j]
		if categoryOrder[a.Category] != categoryOrder[b.Category] {
			return categoryOrder[a.Category] < categoryOrder[b.Category]
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Raw < b.Raw
	})
	sort.Slice(c.res.FrontmatterLinks, func(i, j int) bool {
		a, b := c.res.FrontmatterLinks[i], c.res.FrontmatterLinks[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Original < b.Original
	})
}

var categoryOrder = map[string]int{
	CatFiles: 0, CatLinks: 1, CatBacklinks: 2, CatUnresolved: 3,
	CatTagsNote: 4, CatTagsTag: 5, CatProperties: 6, CatSearch: 7,
	CatOrphans: 8, CatOrphansAll: 9, CatDeadends: 10, CatDeadendsAll: 11,
	CatAliases: 12, CatFolders: 13, CatPropNames: 14, CatTasks: 15,
	CatOutline: 16, CatSearchRecall: 17, CatRename: 18,
	CatWordcount: 19, CatTemplates: 20, CatTemplateRead: 21, CatDailyPath: 22,
	copyCategory("prepend"): 23, copyCategory("append-heading"): 24, copyCategory("property-set"): 25,
	copyCategory("property-remove"): 26, copyCategory("task"): 27, copyCategory("daily-append"): 28,
	copyCategory("bases"): 29,
	CatSearchSyntax:       30, copyCategory(CatSearchSyntax): 31,
}

// optionalCategories only get summary rows when something was compared or
// failed in them; the others always have a row.
var optionalCategories = map[string]bool{
	CatWordcount: true, CatTemplates: true, CatTemplateRead: true, CatDailyPath: true,
	copyCategory("prepend"): true, copyCategory("append-heading"): true, copyCategory("property-set"): true,
	copyCategory("property-remove"): true, copyCategory("task"): true, copyCategory("daily-append"): true,
	copyCategory("bases"): true,
	CatSearchSyntax:       true, copyCategory(CatSearchSyntax): true,
}

// notePair holds the canonical path (Obsidian's spelling) of a note present on both sides.
type notePair struct {
	Path string
	Obs  *obsNote
	Srv  *srvNote
}

func (c *comparer) compareFiles() []notePair {
	var both []notePair
	obsKeys := map[string]bool{}
	for _, p := range c.obs.Markdown {
		k := strings.ToLower(p)
		obsKeys[k] = true
		if sn, ok := c.srv.Notes[k]; ok {
			both = append(both, notePair{Path: p, Obs: c.obs.Notes[p], Srv: sn})
			c.record(Item{Category: CatFiles, Scope: c.scope(p), Class: ClassSame, Path: p})
		} else {
			c.record(Item{Category: CatFiles, Scope: c.scope(p), Class: "only-obsidian", Path: p, Detail: "markdown file known to Obsidian but not to obs-srv"})
		}
	}
	for k, sn := range c.srv.Notes {
		if !obsKeys[k] {
			c.record(Item{Category: CatFiles, Scope: c.scope(sn.Meta.Path), Class: "only-obs-srv", Path: sn.Meta.Path, Detail: "note known to obs-srv but not to Obsidian"})
		}
	}
	sort.Slice(both, func(i, j int) bool { return both[i].Path < both[j].Path })
	// A nil Obsidian note record (listed but without cache entry) behaves as empty.
	for i := range both {
		if both[i].Obs == nil {
			both[i].Obs = &obsNote{}
		}
	}
	return both
}

// ---- links ----

type linkRec struct {
	Line    int // 1-based
	Raw     string
	Target  string // link path without fragment
	Dest    string // Obsidian destination, "" when unresolved
	SrvLink api.Link
}

func normRaw(s string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "!"))
}

func linkPathOf(link string) string {
	if i := strings.Index(link, "#"); i >= 0 {
		link = link[:i]
	}
	return strings.TrimSpace(link)
}

// obsRecs returns Obsidian links of a note keyed by "line|raw#ordinal".
func obsRecs(p notePair) map[string]linkRec {
	out := map[string]linkRec{}
	ord := map[string]int{}
	for _, l := range p.Obs.allLinks() {
		r := linkRec{Line: l.Line + 1, Raw: normRaw(l.Original), Target: linkPathOf(l.Link)}
		if l.Dest != nil {
			r.Dest = *l.Dest
		}
		if r.Target == "" { // [[#heading]] points at the note itself
			r.Dest = p.Path
		}
		out[recKey(r, ord)] = r
	}
	return out
}

func srvRecs(p notePair) map[string]linkRec {
	out := map[string]linkRec{}
	ord := map[string]int{}
	for _, l := range p.Srv.Links {
		r := linkRec{Line: l.Line, Raw: normRaw(l.Raw), Target: linkPathOf(l.Target), SrvLink: l}
		out[recKey(r, ord)] = r
	}
	return out
}

func recKey(r linkRec, ord map[string]int) string {
	base := fmt.Sprintf("%07d|%s", r.Line, r.Raw)
	n := ord[base]
	ord[base] = n + 1
	return fmt.Sprintf("%s#%d", base, n)
}

func (c *comparer) compareLinks(both []notePair) {
	for _, p := range both {
		scope := c.scope(p.Path)
		o, s := obsRecs(p), srvRecs(p)
		keys := map[string]bool{}
		for k := range o {
			keys[k] = true
		}
		for k := range s {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			or, inO := o[k]
			sr, inS := s[k]
			it := Item{Category: CatLinks, Scope: scope, Path: p.Path}
			switch {
			case inO && !inS:
				it.Class, it.Line, it.Raw, it.Obsidian = ClassMissingInSrv, or.Line, or.Raw, destText(or.Dest)
				it.Detail = "parser difference: link found by Obsidian only"
			case !inO && inS:
				it.Class, it.Line, it.Raw, it.ObsSrv = ClassMissingInObs, sr.Line, sr.Raw, srvText(sr.SrvLink)
				it.Detail = "parser difference: link found by obs-srv only"
			default:
				c.classify(&it, p.Path, or, sr)
			}
			c.record(it)
		}
	}
}

func destText(d string) string {
	if d == "" {
		return "(unresolved)"
	}
	return d
}

func srvText(l api.Link) string {
	switch l.Resolution {
	case api.ResolvedKind, api.AliasKind, api.SelfKind:
		return l.Resolved
	case api.AmbiguousKind:
		return "ambiguous: " + strings.Join(l.Candidates, ", ")
	}
	return "(unresolved)"
}

func (c *comparer) classify(it *Item, source string, or, sr linkRec) {
	it.Line, it.Raw, it.Obsidian, it.ObsSrv = or.Line, or.Raw, destText(or.Dest), srvText(sr.SrvLink)
	l := sr.SrvLink
	switch l.Resolution {
	case api.AmbiguousKind:
		it.Class, it.Candidates = ClassAmbiguous, l.Candidates
		it.Detail = "Obsidian picks " + destText(or.Dest) + "; " + candidatePosition(or.Dest, l.Candidates)
	case api.ResolvedKind, api.AliasKind, api.SelfKind:
		res := l.Resolved
		if res == "" && l.Resolution == api.SelfKind {
			res = source
		}
		it.ObsSrv = res
		it.tieBreak = l.Resolution == api.ResolvedKind && len(l.Candidates) > 1
		switch {
		case or.Dest == "":
			it.Class = ClassOnlySrv
			if l.Resolution == api.AliasKind {
				it.Detail = "obs-srv resolves through a frontmatter alias; Obsidian does not"
			}
		case strings.EqualFold(or.Dest, res):
			it.Class = ClassSame
		default:
			it.Class = ClassDifferentTarget
		}
	default:
		if or.Dest == "" {
			it.Class = ClassSame
		} else {
			it.Class = ClassOnlyObsidian
		}
	}
}

func candidatePosition(dest string, cands []string) string {
	if dest == "" {
		return "Obsidian leaves it unresolved"
	}
	for i, cand := range cands {
		if strings.EqualFold(cand, dest) {
			return fmt.Sprintf("it is candidate %d of %d in obs-srv order", i+1, len(cands))
		}
	}
	return "it is not among obs-srv's candidates"
}

// ---- backlinks and unresolved ----

func (c *comparer) compareBacklinks(both []notePair) {
	obsB := map[string]map[string]string{} // lower target -> lower source -> source
	srvB := map[string]map[string]string{}
	display := map[string]string{}
	add := func(m map[string]map[string]string, target, source string) {
		if strings.EqualFold(target, source) {
			return
		}
		k := strings.ToLower(target)
		display[k] = target
		if m[k] == nil {
			m[k] = map[string]string{}
		}
		m[k][strings.ToLower(source)] = source
	}
	for _, p := range both {
		for _, l := range p.Obs.allLinks() {
			if l.Dest != nil && linkPathOf(l.Link) != "" {
				add(obsB, *l.Dest, p.Path)
			}
		}
		for _, l := range p.Srv.Links {
			if l.Resolution == api.ResolvedKind || l.Resolution == api.AliasKind {
				add(srvB, l.Resolved, p.Path)
			}
		}
	}
	targets := map[string]bool{}
	for k := range obsB {
		targets[k] = true
	}
	for k := range srvB {
		targets[k] = true
	}
	for _, k := range sortedKeys(targets) {
		it := Item{Category: CatBacklinks, Scope: c.scope(display[k]), Path: display[k], Class: ClassSame}
		it.OnlyObsidian, it.OnlyObsSrv = setDiff(obsB[k], srvB[k]), setDiff(srvB[k], obsB[k])
		if len(it.OnlyObsidian)+len(it.OnlyObsSrv) > 0 {
			it.Class = "different"
		} else {
			it.OnlyObsidian, it.OnlyObsSrv = nil, nil
		}
		c.record(it)
	}
}

func (c *comparer) compareUnresolved(both []notePair) {
	type ent struct{ source, text string }
	obsU, srvU := map[string]ent{}, map[string]ent{}
	for _, p := range both {
		for _, l := range p.Obs.allLinks() {
			if t := linkPathOf(l.Link); l.Dest == nil && t != "" {
				obsU[strings.ToLower(p.Path+"\x00"+t)] = ent{p.Path, t}
			}
		}
		for _, l := range p.Srv.Links {
			if t := linkPathOf(l.Target); l.Resolution == api.UnresolvedKind && t != "" {
				srvU[strings.ToLower(p.Path+"\x00"+t)] = ent{p.Path, t}
			}
		}
	}
	keys := map[string]bool{}
	for k := range obsU {
		keys[k] = true
	}
	for k := range srvU {
		keys[k] = true
	}
	for _, k := range sortedKeys(keys) {
		o, inO := obsU[k]
		s, inS := srvU[k]
		e := o
		if !inO {
			e = s
		}
		it := Item{Category: CatUnresolved, Scope: c.scope(e.source), Path: e.source, Raw: e.text}
		switch {
		case inO && inS:
			it.Class = ClassSame
		case inO:
			it.Class, it.Detail = "only-obsidian", "unresolved in Obsidian, not unresolved in obs-srv"
		default:
			it.Class, it.Detail = "only-obs-srv", "unresolved in obs-srv, not unresolved in Obsidian"
		}
		c.record(it)
	}
}

// ---- tags ----

// normTags splits, strips '#', lower-cases, de-duplicates and sorts.
func normTags(values ...any) []string {
	set := map[string]bool{}
	for _, v := range values {
		for _, s := range flatten(v) {
			for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
				if f = strings.ToLower(strings.TrimLeft(strings.TrimSpace(f), "#")); f != "" {
					set[f] = true
				}
			}
		}
	}
	return sortedKeys(set)
}

// flatten turns a YAML scalar or list into trimmed strings.
func flatten(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if s := strings.TrimSpace(t); s != "" {
			return []string{s}
		}
		return nil
	case []string:
		var out []string
		for _, s := range t {
			out = append(out, flatten(s)...)
		}
		return out
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, flatten(e)...)
		}
		return out
	case float64:
		return []string{formatFloat(t)}
	case float32:
		return []string{formatFloat(float64(t))}
	default:
		return []string{strings.TrimSpace(fmt.Sprint(t))}
	}
}

// formatFloat renders a YAML number without an exponent so that both sides
// print 1063001 rather than 1.063001e+06.
func formatFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func obsTags(n *obsNote) []string {
	var inline []any
	for _, t := range n.Tags {
		inline = append(inline, t)
	}
	return normTags(append(inline, n.Frontmatter["tags"], n.Frontmatter["tag"])...)
}

func (c *comparer) compareTags(both []notePair) {
	srvByNote := map[string]map[string]bool{}
	for _, tc := range c.srv.Tags.Tags {
		tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(tc.Tag), "#"))
		for _, n := range tc.Notes {
			k := strings.ToLower(n)
			if srvByNote[k] == nil {
				srvByNote[k] = map[string]bool{}
			}
			srvByNote[k][tag] = true
		}
	}
	// per tag: scope -> tag -> side -> notes
	type sides struct{ obs, srv map[string]string }
	perTag := map[string]map[string]*sides{scopeMain: {}, scopeOther: {}}
	touch := func(scope, tag string) *sides {
		s := perTag[scope][tag]
		if s == nil {
			s = &sides{map[string]string{}, map[string]string{}}
			perTag[scope][tag] = s
		}
		return s
	}
	for _, p := range both {
		scope := c.scope(p.Path)
		ot := obsTags(p.Obs)
		st := sortedKeys(srvByNote[strings.ToLower(p.Path)])
		for _, t := range ot {
			touch(scope, t).obs[strings.ToLower(p.Path)] = p.Path
		}
		for _, t := range st {
			touch(scope, t).srv[strings.ToLower(p.Path)] = p.Path
		}
		it := Item{Category: CatTagsNote, Scope: scope, Path: p.Path, Class: ClassSame}
		it.OnlyObsidian, it.OnlyObsSrv = diffSlices(ot, st), diffSlices(st, ot)
		if len(it.OnlyObsidian)+len(it.OnlyObsSrv) > 0 {
			it.Class = "different"
		} else {
			it.OnlyObsidian, it.OnlyObsSrv = nil, nil
		}
		c.record(it)
	}
	for _, scope := range []string{scopeMain, scopeOther} {
		for _, tag := range sortedKeys(perTag[scope]) {
			s := perTag[scope][tag]
			it := Item{Category: CatTagsTag, Scope: scope, Path: "#" + tag, Class: ClassSame}
			it.OnlyObsidian, it.OnlyObsSrv = mapDiff(s.obs, s.srv), mapDiff(s.srv, s.obs)
			if len(it.OnlyObsidian)+len(it.OnlyObsSrv) > 0 {
				it.Class = "different"
				it.Detail = fmt.Sprintf("notes: obsidian %d, obs-srv %d", len(s.obs), len(s.srv))
			} else {
				it.OnlyObsidian, it.OnlyObsSrv = nil, nil
			}
			c.record(it)
		}
	}
}

// ---- properties ----

func scalar(v any) string { return strings.Join(flatten(v), " ") }

func normAliases(v any) []string {
	return sortedKeys(toSet(flatten(v)))
}

func (c *comparer) compareProperties(both []notePair) {
	for _, p := range both {
		scope := c.scope(p.Path)
		fm := p.Obs.Frontmatter
		aliasVals := []any{fm["aliases"], fm["alias"]}
		type field struct {
			name     string
			obs, srv string
		}
		fields := []field{
			{"kind", scalar(fm["kind"]), strings.TrimSpace(p.Srv.Meta.Kind)},
			{"summary", scalar(fm["summary"]), strings.TrimSpace(p.Srv.Meta.Summary)},
			// Compare the frontmatter values on both sides; alias semantics
			// (string-only) are compared in the aliases category.
			{"aliases", strings.Join(normAliases(aliasVals), " | "), strings.Join(normAliases([]any{p.Srv.Frontmatter["aliases"], p.Srv.Frontmatter["alias"]}), " | ")},
			{"tags", strings.Join(normTags(fm["tags"], fm["tag"]), " "), strings.Join(normTags(p.Srv.Frontmatter["tags"], p.Srv.Frontmatter["tag"]), " ")},
		}
		for _, f := range fields {
			it := Item{Category: CatProperties, Scope: scope, Path: p.Path, Class: ClassSame, Raw: f.name}
			if f.obs != f.srv {
				it.Class = "different"
				it.Obsidian, it.ObsSrv = f.obs, f.srv
			}
			c.record(it)
		}
	}
}

// ---- search ----

// searchCap is the result count of the ordering comparison.
const searchCap = 30

// compareSearch scores one query: obsPaths is Obsidian's list (already
// restricted to the spaces), srvPaths is obs-srv's.
func (c *comparer) compareSearch(query string, obsPaths, srvPaths []string) QueryResult {
	const capN = searchCap
	// With Obsidian at the cap, which hits it returns depends on its ranking,
	// so the overlap is reported but not counted in the summary.
	capped := len(obsPaths) >= capN
	if len(obsPaths) > capN {
		obsPaths = obsPaths[:capN]
	}
	srvSet := toSet(lowerAll(srvPaths))
	qr := QueryResult{Query: query, ObsidianCount: len(obsPaths), SrvCount: len(srvPaths), Coverage: -1, Recall: -1, Capped: capped}
	for _, p := range obsPaths {
		it := Item{Category: CatSearch, Scope: c.scope(p), Path: p, Raw: query, Class: ClassSame}
		if srvSet[strings.ToLower(p)] {
			qr.Both++
		} else {
			qr.Misses = append(qr.Misses, p)
			it.Class, it.Detail = "missed-by-obs-srv", "found by Obsidian search, not by obs-srv"
		}
		if !capped {
			c.record(it)
		}
	}
	if qr.ObsidianCount > 0 {
		qr.Coverage = float64(qr.Both) / float64(qr.ObsidianCount)
	}
	return qr
}

// ---- helpers ----

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func toSet(in []string) map[string]bool {
	m := make(map[string]bool, len(in))
	for _, s := range in {
		m[s] = true
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// setDiff returns display values of a that are not in b.
func setDiff(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if _, ok := b[k]; !ok {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func mapDiff(a, b map[string]string) []string { return setDiff(a, b) }

func diffSlices(a, b []string) []string {
	bs := toSet(b)
	var out []string
	for _, s := range a {
		if !bs[s] {
			out = append(out, s)
		}
	}
	return out
}

func (c *comparer) collectFrontmatterLinks() {
	for p, n := range c.obs.Notes {
		for _, l := range n.FrontmatterLinks {
			d := ""
			if l.Dest != nil {
				d = *l.Dest
			}
			c.res.FrontmatterLinks = append(c.res.FrontmatterLinks, FMLink{Path: p, Key: l.Key, Original: l.Original, Dest: d})
		}
	}
}
