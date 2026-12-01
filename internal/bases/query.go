package bases

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// Row is one result row; Values holds the rendered text per column.
type Row struct {
	Path   string
	Values map[string]any // rendered text per column; nil for a missing value
}

// Result is the outcome of querying one view.
type Result struct {
	View    string
	Columns []string
	Rows    []Row
}

type query struct {
	b            *Base
	now          time.Time
	formulaCache map[string]*Expr
}

// formula returns the compiled formula, parsing it on first use.
func (q *query) formula(name string) (*Expr, error) {
	if e, ok := q.formulaCache[name]; ok {
		return e, nil
	}
	src, ok := q.b.formulas[name]
	if !ok {
		return nil, fmt.Errorf("unknown formula %q", "formula."+name)
	}
	e, err := ParseExpr(src)
	if err != nil {
		return nil, fmt.Errorf("formula %q: %w", name, err)
	}
	q.formulaCache[name] = e
	return e, nil
}

// compiledFilter is a filterNode with parsed expressions.
type compiledFilter struct {
	op   string
	expr *Expr
	kids []*compiledFilter
}

func compileFilter(n *filterNode, where string) (*compiledFilter, error) {
	if n == nil {
		return nil, nil
	}
	c := &compiledFilter{op: n.op}
	if n.op == "" {
		e, err := ParseExpr(n.expr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		c.expr = e
		return c, nil
	}
	for _, k := range n.kids {
		ck, err := compileFilter(k, where)
		if err != nil {
			return nil, err
		}
		c.kids = append(c.kids, ck)
	}
	return c, nil
}

func (f *compiledFilter) match(c *evalCtx) bool {
	if f == nil {
		return true
	}
	switch f.op {
	case "":
		return truthy(c.eval(f.expr.root))
	case "and":
		for _, k := range f.kids {
			if !k.match(c) {
				return false
			}
		}
		return true
	case "or":
		for _, k := range f.kids {
			if k.match(c) {
				return true
			}
		}
		return false
	}
	for _, k := range f.kids { // not: none of the filters hold
		if k.match(c) {
			return false
		}
	}
	return true
}

// propRef is a resolved property id such as "file.name" or "note.status".
type propRef struct {
	id, ns, name string
}

func (q *query) resolveProp(id string) (propRef, error) {
	switch {
	case strings.HasPrefix(id, "file."):
		name := strings.TrimPrefix(id, "file.")
		if !fileProps[name] {
			return propRef{}, fmt.Errorf("unsupported property %q", id)
		}
		return propRef{id, "file", name}, nil
	case strings.HasPrefix(id, "formula."):
		name := strings.TrimPrefix(id, "formula.")
		if _, ok := q.b.formulas[name]; !ok {
			return propRef{}, fmt.Errorf("unknown formula %q", id)
		}
		return propRef{id, "formula", name}, nil
	case strings.HasPrefix(id, "note."):
		return propRef{id, "note", strings.TrimPrefix(id, "note.")}, nil
	}
	return propRef{id, "note", id}, nil
}

func (p propRef) value(c *evalCtx) any { return c.member(nsVal(p.ns), p.name) }

// defaultNames are the column titles of built-in file properties.
var defaultNames = map[string]string{
	"name": "file name", "basename": "file base name", "path": "file path", "folder": "folder",
	"ext": "file extension", "size": "file size", "mtime": "modified time", "ctime": "created time",
	"tags": "file tags", "links": "file links",
}

func (q *query) displayName(p propRef) string {
	if dn, ok := q.b.display[p.id]; ok {
		return dn
	}
	if p.ns == "note" {
		for _, id := range []string{"note." + p.name, p.name} {
			if dn, ok := q.b.display[id]; ok {
				return dn
			}
		}
	}
	if p.ns == "file" {
		return defaultNames[p.name]
	}
	return p.name
}

type outRow struct {
	file *File
	keys []any
}

// Query evaluates a view (the first one when view is empty) over files. The
// caller supplies every candidate file; global and view filters are applied
// here. now fixes now() and today().
func (b *Base) Query(viewName string, files []*File, now time.Time) (*Result, error) {
	v, err := b.findView(viewName)
	if err != nil {
		return nil, err
	}
	q := &query{b: b, now: now, formulaCache: map[string]*Expr{}}

	global, err := compileFilter(b.filters, "global filters")
	if err != nil {
		return nil, err
	}
	viewFilter, err := compileFilter(v.filters, fmt.Sprintf("view %q filters", v.name))
	if err != nil {
		return nil, err
	}
	order := v.order
	if len(order) == 0 {
		order = []string{"file.name"}
	}
	cols := make([]propRef, len(order))
	res := &Result{View: v.name, Columns: make([]string, len(order))}
	for i, id := range order {
		if cols[i], err = q.resolveProp(id); err != nil {
			return nil, fmt.Errorf("view %q order: %w", v.name, err)
		}
		res.Columns[i] = q.displayName(cols[i])
	}
	sorts := make([]propRef, len(v.sort))
	for i, k := range v.sort {
		if sorts[i], err = q.resolveProp(k.property); err != nil {
			return nil, fmt.Errorf("view %q sort: %w", v.name, err)
		}
	}

	var rows []outRow
	ctxs := make(map[*File]*evalCtx)
	for _, f := range files {
		if !strings.EqualFold(path.Ext(f.Path), ".md") {
			continue // only notes are candidates; attachments and .base files never produce rows
		}
		c := &evalCtx{q: q, f: f, formulas: map[string]any{}}
		matched := global.match(c) && viewFilter.match(c)
		var keys []any
		if matched {
			keys = make([]any, len(sorts))
			for i, p := range sorts {
				keys[i] = p.value(c)
			}
		}
		if c.err != nil {
			return nil, fmt.Errorf("view %q, file %q: %w", v.name, f.Path, c.err)
		}
		if matched {
			ctxs[f] = c
			rows = append(rows, outRow{file: f, keys: keys})
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		for k, key := range v.sort {
			c := compareKeys(a.keys[k], b.keys[k], key.desc)
			if c != 0 {
				return c < 0
			}
		}
		return a.file.Path < b.file.Path
	})
	if v.limit > 0 && len(rows) > v.limit {
		rows = rows[:v.limit]
	}

	res.Rows = make([]Row, len(rows))
	for i, r := range rows {
		c := ctxs[r.file]
		vals := make(map[string]any, len(cols))
		for j, p := range cols {
			vals[res.Columns[j]] = cellValue(p, p.value(c))
		}
		if c.err != nil {
			return nil, fmt.Errorf("view %q, file %q: %w", v.name, r.file.Path, c.err)
		}
		res.Rows[i] = Row{Path: r.file.Path, Values: vals}
	}
	return res, nil
}

// compareKeys orders two sort keys; missing values come last in both
// directions.
func compareKeys(a, b any, desc bool) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	c := sortCompare(a, b)
	if desc {
		return -c
	}
	return c
}

// cellValue renders one cell. A missing value is nil (JSON null). The
// frontmatter tags property shows its tags with a leading '#', like Obsidian.
func cellValue(p propRef, v any) any {
	if v == nil {
		return nil
	}
	if l, ok := v.([]any); ok && len(l) == 0 {
		return nil // an empty list renders as null, like a missing value
	}
	if l, ok := v.([]any); ok && p.ns == "note" && p.name == "tags" {
		tagged := make([]any, len(l))
		for i, e := range l {
			if s, ok := e.(string); ok {
				e = "#" + strings.TrimPrefix(s, "#")
			}
			tagged[i] = e
		}
		v = tagged
	}
	return render(v)
}
