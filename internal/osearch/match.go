package osearch

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Match reports whether the note satisfies the query.
func (q *Query) Match(d *Doc) bool {
	return q.root.eval(newCtx(d))
}

// Snippet returns the first line of the note that contains a positive
// (non-negated) text term of the query, trimmed; "" when there is none.
func (q *Query) Snippet(d *Doc) string {
	var hl []highlighter
	q.root.highlights(&hl, false, false)
	if len(hl) == 0 {
		return ""
	}
	for _, line := range splitLines(d.Content) {
		for _, h := range hl {
			if h.matches(line) {
				return clipRunes(strings.TrimSpace(line), 300)
			}
		}
	}
	return ""
}

const (
	targetAny = iota // file name or content
	targetName
	targetPath
	targetContent
)

// ctx is the evaluation state: the note, the text plain terms are matched
// against and the options inherited from enclosing operators.
type ctx struct {
	doc       *Doc
	target    int
	matchCase bool
	text      string // content in the current scope (whole file, line, block, ...)
	lower     string // lower-cased text
	inScope   bool   // text is a part of the file; file name does not apply
	view      *docView
}

func newCtx(d *Doc) *ctx {
	lower := d.Lower
	if lower == "" {
		lower = strings.ToLower(d.Content)
	}
	return &ctx{doc: d, text: d.Content, lower: lower, view: &docView{doc: d}}
}

// with returns a copy of c for evaluating an inner expression.
func (c *ctx) with(f func(*ctx)) *ctx {
	cp := *c
	f(&cp)
	return &cp
}

func (c *ctx) fileName() string { return path.Base(c.doc.Path) }

type node interface {
	eval(c *ctx) bool
	// highlights collects text terms usable for snippets. negated is true
	// under a '-'; matchCase is the inherited case sensitivity.
	highlights(out *[]highlighter, negated, matchCase bool)
}

type highlighter struct {
	term      *termNode
	matchCase bool
}

func (h highlighter) matches(line string) bool {
	return h.term.matchText(line, strings.ToLower(line), h.matchCase)
}

type andNode []node

func (n andNode) eval(c *ctx) bool {
	for _, x := range n {
		if !x.eval(c) {
			return false
		}
	}
	return true
}

func (n andNode) highlights(out *[]highlighter, neg, mc bool) {
	for _, x := range n {
		x.highlights(out, neg, mc)
	}
}

type orNode []node

func (n orNode) eval(c *ctx) bool {
	for _, x := range n {
		if x.eval(c) {
			return true
		}
	}
	return false
}

func (n orNode) highlights(out *[]highlighter, neg, mc bool) {
	for _, x := range n {
		x.highlights(out, neg, mc)
	}
}

type notNode struct{ inner node }

func (n notNode) eval(c *ctx) bool { return !n.inner.eval(c) }

func (n notNode) highlights(out *[]highlighter, neg, mc bool) {
	n.inner.highlights(out, !neg, mc)
}

// termNode is a word, a phrase or a regular expression.
type termNode struct {
	text  string
	lower string
	re    *jsRegex
}

func (t *termNode) matchText(s, lower string, matchCase bool) bool {
	switch {
	case t.re != nil:
		return t.re.match(s, matchCase)
	case matchCase:
		return strings.Contains(s, t.text)
	default:
		return strings.Contains(lower, t.lower)
	}
}

func (t *termNode) eval(c *ctx) bool {
	switch c.target {
	case targetName:
		return t.matchString(c.fileName(), c.matchCase)
	case targetPath:
		return t.matchString(c.doc.Path, c.matchCase)
	case targetContent:
		return t.matchText(c.text, c.lower, c.matchCase)
	}
	if !c.inScope && t.matchString(c.fileName(), c.matchCase) {
		return true
	}
	return t.matchText(c.text, c.lower, c.matchCase)
}

func (t *termNode) matchString(s string, matchCase bool) bool {
	return t.matchText(s, strings.ToLower(s), matchCase)
}

func (t *termNode) highlights(out *[]highlighter, neg, mc bool) {
	if !neg {
		*out = append(*out, highlighter{t, mc})
	}
}

// targetNode restricts plain terms to the file name, path or content.
type targetNode struct {
	target int
	inner  node
}

func (n targetNode) eval(c *ctx) bool {
	return n.inner.eval(c.with(func(x *ctx) { x.target = n.target }))
}

func (n targetNode) highlights(out *[]highlighter, neg, mc bool) {
	if n.target == targetContent {
		n.inner.highlights(out, neg, mc)
	}
}

// caseNode sets case sensitivity for its inner expression.
type caseNode struct {
	sensitive bool
	inner     node
}

func (n caseNode) eval(c *ctx) bool {
	return n.inner.eval(c.with(func(x *ctx) { x.matchCase = n.sensitive }))
}

func (n caseNode) highlights(out *[]highlighter, neg, _ bool) {
	n.inner.highlights(out, neg, n.sensitive)
}

// tagNode matches a tag and every tag nested below it.
type tagNode struct{ tag string } // lower-case, without '#'

func (n tagNode) eval(c *ctx) bool {
	for _, t := range c.doc.Tags {
		t = strings.ToLower(strings.TrimPrefix(t, "#"))
		if t == n.tag || strings.HasPrefix(t, n.tag+"/") {
			return true
		}
	}
	return false
}

func (tagNode) highlights(*[]highlighter, bool, bool) {}

// propNode tests a frontmatter property: its presence, or (with value) its
// text form, where list values match when any element does.
type propNode struct {
	name  string
	value node // nil: presence only
}

func (n propNode) eval(c *ctx) bool {
	v, ok := lookupProperty(c.doc.Frontmatter, n.name)
	if !ok {
		return false
	}
	if n.value == nil {
		return true
	}
	for _, s := range propertyTexts(v) {
		vc := c.with(func(x *ctx) {
			x.target = targetContent
			x.inScope = true
			x.text = s
			x.lower = strings.ToLower(s)
		})
		if n.value.eval(vc) {
			return true
		}
	}
	return false
}

func (propNode) highlights(*[]highlighter, bool, bool) {}

func lookupProperty(fm map[string]any, name string) (any, bool) {
	if v, ok := fm[name]; ok {
		return v, true
	}
	for k, v := range fm {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return nil, false
}

// propertyTexts flattens a YAML value into the strings a term is tested on.
func propertyTexts(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{""}
	case string:
		return []string{x}
	case []string:
		return x
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, propertyTexts(e)...)
		}
		return out
	default:
		return []string{fmt.Sprint(x)}
	}
}

const (
	scopeLine = iota
	scopeBlock
	scopeSection
	scopeTask
	scopeTaskTodo
	scopeTaskDone
)

// scopeNode requires its inner expression to hold within a single unit of
// the note: a line, block, section or task line.
type scopeNode struct {
	kind  int
	inner node
}

func (n scopeNode) eval(c *ctx) bool {
	for _, unit := range c.view.units(n.kind) {
		uc := c.with(func(x *ctx) {
			x.target = targetContent
			x.inScope = true
			x.text = unit
			x.lower = strings.ToLower(unit)
		})
		if n.inner.eval(uc) {
			return true
		}
	}
	return false
}

func (n scopeNode) highlights(out *[]highlighter, neg, mc bool) {
	n.inner.highlights(out, neg, mc)
}

// docView lazily splits a note into scopes.
type docView struct {
	doc      *Doc
	lines    []string
	haveLine bool
	blocks   []string
	haveBlk  bool
	sections []string
	haveSect bool
}

func (v *docView) units(kind int) []string {
	switch kind {
	case scopeLine:
		return v.getLines()
	case scopeBlock:
		if !v.haveBlk {
			v.blocks, v.haveBlk = splitBlocks(v.getLines()), true
		}
		return v.blocks
	case scopeSection:
		if !v.haveSect {
			v.sections, v.haveSect = splitSections(v.getLines(), v.doc.HeadingLines), true
		}
		return v.sections
	}
	var out []string
	for _, t := range v.doc.Tasks {
		if kind == scopeTaskTodo && t.Status != " " {
			continue
		}
		if kind == scopeTaskDone && t.Status != "x" && t.Status != "X" {
			continue
		}
		out = append(out, t.Text)
	}
	return out
}

func (v *docView) getLines() []string {
	if !v.haveLine {
		v.lines, v.haveLine = splitLines(v.doc.Content), true
	}
	return v.lines
}

func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

var listItemRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s`)

// splitBlocks groups lines into paragraphs and list items: a blank line ends
// a block and a list item starts a new one.
func splitBlocks(lines []string) []string {
	var out, cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, "\n"))
			cur = nil
		}
	}
	for _, l := range lines {
		switch {
		case strings.TrimSpace(l) == "":
			flush()
		case listItemRe.MatchString(l):
			flush()
			cur = append(cur, l)
		default:
			cur = append(cur, l)
		}
	}
	flush()
	return out
}

// splitSections cuts lines at heading lines (1-based); text before the first
// heading is a section of its own.
func splitSections(lines []string, headings []int) []string {
	var out []string
	start := 0
	for _, h := range headings {
		i := h - 1
		if i <= start || i >= len(lines) {
			continue
		}
		out = append(out, strings.Join(lines[start:i], "\n"))
		start = i
	}
	return append(out, strings.Join(lines[start:], "\n"))
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
