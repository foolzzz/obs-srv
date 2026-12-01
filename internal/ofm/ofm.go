// Package ofm parses Obsidian Flavored Markdown: frontmatter, wikilinks and
// embeds, headings, block ids and tags. It does not render.
package ofm

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

// Heading is an ATX/setext heading in the note body.
type Heading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"` // 1-based line in the whole file
}

// Block is a block id ("^id" at the end of a paragraph or list item).
type Block struct {
	ID   string `json:"id"`
	Line int    `json:"line"`
}

// Link is one wikilink or embed occurrence.
type Link struct {
	Line        int    // 1-based line in the whole file
	Start, End  int    // byte offsets of Raw in the file content (Raw == content[Start:End])
	Raw         string // exact source text, including the leading "!" for embeds
	Target      string // link path without fragment/alias, unescaped and trimmed; "" for [[#heading]]
	Fragment    string // text after '#', without the '#' (e.g. "Heading" or "^blockid")
	Alias       string // display text after '|'
	Embed       bool
	EscapedPipe bool // the alias separator was written as `\|` (wikilinks inside tables)
}

// Task is a checkbox list item ("- [ ] text").
type Task struct {
	Line   int    `json:"line"`   // 1-based line in the whole file
	Status string `json:"status"` // the single character between the brackets
	Text   string `json:"text"`
}

// Parsed is everything the index needs from one markdown file.
type Parsed struct {
	Frontmatter    map[string]any // nil when absent or invalid
	FrontmatterRaw string         // YAML between the --- fences, without fences
	FrontmatterErr string         // YAML parse error, if any; the note is still indexed
	BodyStart      int            // byte offset of the body (after the closing fence)
	Aliases        []string       // from frontmatter "aliases" (list or single string)
	Tags           []string       // frontmatter "tags" + inline #tags, without '#', deduped case-insensitively, first spelling wins
	Headings       []Heading
	Blocks         []Block
	Links          []Link // in document order; links inside code spans/blocks and frontmatter are excluded
	Tasks          []Task // checkbox items outside frontmatter and code, in document order
}

var (
	linkRe  = regexp.MustCompile(`!?\[\[([^\[\]\n]+?)\]\]`)
	blockRe = regexp.MustCompile(`(?:^|\s)\^([A-Za-z0-9-]+)\s*$`)
	// A tag runs until whitespace, ASCII punctuation other than '-', '_' and
	// '/', or the General/Supplemental Punctuation blocks; CJK punctuation and
	// fullwidth forms stay inside the tag.
	// Where a tag may start is decided separately in scanInlineTags.
	tagRe = regexp.MustCompile("#([^\\s!-,.:-@\\[-\\^`{-~\\x{2000}-\\x{206F}\\x{2E00}-\\x{2E7F}]+)")
	// Link destination of an inline markdown link; the link text stays scannable.
	// A destination containing spaces (other than before a quoted title) is not
	// a destination, so its content stays plain text.
	mdLinkDestRe = regexp.MustCompile(`\]\(\s*(?:<[^>\n]*>|[^\s()<>]*)(?:\s+(?:"[^"\n]*"|'[^'\n]*'))?\s*\)`)
	// An HTML tag (or comment) ending at the end of the matched text.
	htmlTagEndRe = regexp.MustCompile(`<(?:/?[A-Za-z][^<>\n]*|!--[^\n]*?--)>$`)
	urlRe        = regexp.MustCompile(`(?:https?|ftp)://[^\s<>)\]]+`)
	tagSplitRe   = regexp.MustCompile(`[,\s]+`)

	md = goldmark.New(goldmark.WithExtensions(extension.GFM))
)

// span is a half-open byte range [s, e) of the file content.
type span struct{ s, e int }

// ranges is a sorted, non-overlapping set of spans.
type ranges []span

func newRanges(in []span) ranges {
	sort.Slice(in, func(i, j int) bool { return in[i].s < in[j].s })
	var out ranges
	for _, sp := range in {
		if sp.e <= sp.s {
			continue
		}
		if n := len(out); n > 0 && sp.s <= out[n-1].e {
			if sp.e > out[n-1].e {
				out[n-1].e = sp.e
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

func (r ranges) contains(pos int) bool {
	i := sort.Search(len(r), func(i int) bool { return r[i].e > pos })
	return i < len(r) && r[i].s <= pos
}

func (r ranges) overlaps(s, e int) bool {
	i := sort.Search(len(r), func(i int) bool { return r[i].e > s })
	return i < len(r) && r[i].s < e
}

// Parse parses one markdown file. It never fails: malformed input yields
// best-effort results plus FrontmatterErr.
func Parse(content []byte) Parsed {
	var p Parsed
	parseFrontmatter(content, &p)
	body := content[p.BodyStart:]

	lines := newLineIndex(content)
	code, tables, headings := scanBlocks(content, p.BodyStart, lines)
	p.Headings = headings
	p.Links = scanLinks(content, p.BodyStart, code, lines)
	p.Blocks = scanBlockIDs(body, p.BodyStart, code, lines)
	p.Tasks = scanTasks(content, p.BodyStart, code, lines)

	p.Aliases = frontmatterAliases(p.Frontmatter)
	tags := frontmatterStrings(p.Frontmatter, true, "tags", "tag")
	var skip []span
	for _, l := range p.Links {
		skip = append(skip, span{l.Start, l.End})
	}
	tags = append(tags, scanInlineTags(body, p.BodyStart, code, tables, newRanges(skip))...)
	p.Tags = dedupeFold(tags)
	return p
}

// parseFrontmatter fills Frontmatter*, and BodyStart.
func parseFrontmatter(content []byte, p *Parsed) {
	first, next := nextLine(content, 0)
	if string(trimCR(content[:first])) != "---" {
		return
	}
	for pos := next; pos < len(content); {
		end, nxt := nextLine(content, pos)
		if string(trimCR(content[pos:end])) == "---" {
			p.FrontmatterRaw = string(content[next:pos])
			p.BodyStart = nxt
			if m, err := decodeFrontmatter(p.FrontmatterRaw); err != nil {
				p.FrontmatterErr = err.Error()
			} else {
				p.Frontmatter = m
			}
			return
		}
		pos = nxt
	}
}

// nextLine returns the end of the line starting at pos (excluding '\n') and
// the start of the following line.
func nextLine(b []byte, pos int) (end, next int) {
	for i := pos; i < len(b); i++ {
		if b[i] == '\n' {
			return i, i + 1
		}
	}
	return len(b), len(b)
}

func trimCR(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\r' {
		return b[:n-1]
	}
	return b
}

// lineIndex maps byte offsets to 1-based line numbers and line bounds.
type lineIndex []int // start offset of each line

func newLineIndex(b []byte) lineIndex {
	idx := lineIndex{0}
	for i, c := range b {
		if c == '\n' {
			idx = append(idx, i+1)
		}
	}
	return idx
}

func (l lineIndex) line(off int) int {
	return sort.Search(len(l), func(i int) bool { return l[i] > off })
}

// scanBlocks parses the body with goldmark, only to learn where code is (so
// links, tags and block ids inside it are ignored) and where headings are.
// All offsets are relative to the whole file.
func scanBlocks(content []byte, base int, lines lineIndex) (ranges, ranges, []Heading) {
	body := content[base:]
	doc := md.Parser().Parse(text.NewReader(body))
	var code, tables []span
	var headings []Heading

	lineStart := func(off int) int { // off is a whole-file offset
		return lines[lines.line(off)-1]
	}
	lineEnd := func(off int) int {
		e, _ := nextLine(content, off)
		return e
	}
	isFence := func(off int) bool { // line containing off starts (after blanks) with a fence
		l := strings.TrimLeft(string(content[lineStart(off):lineEnd(off)]), " \t")
		return strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~")
	}

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			ls := n.Lines()
			if ls.Len() == 0 {
				break
			}
			first, last := ls.At(0), ls.At(ls.Len()-1)
			s, e := lineStart(base+first.Start), lineEnd(base+last.Stop-1)
			if _, ok := v.(*ast.FencedCodeBlock); ok {
				if s > 0 && isFence(s-1) {
					s = lineStart(s - 1)
				}
				if e < len(content) && isFence(e+1) {
					e = lineEnd(e + 1)
				}
			}
			code = append(code, span{s, e})
		case *ast.CodeSpan:
			s, e := -1, -1
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					if s < 0 {
						s = t.Segment.Start
					}
					e = t.Segment.Stop
				}
			}
			if s < 0 {
				break
			}
			s, e = base+s, base+e
			// Extend over the backtick delimiters (and one padding space).
			if s > 0 && content[s-1] == ' ' {
				s--
			}
			for s > 0 && content[s-1] == '`' {
				s--
			}
			if e < len(content) && content[e] == ' ' {
				e++
			}
			for e < len(content) && content[e] == '`' {
				e++
			}
			code = append(code, span{s, e})
		case *east.Table:
			// Cell text segments bound the table; used to treat '|' as a boundary.
			s, e := -1, -1
			_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
				if t, ok := c.(*ast.Text); ok && entering {
					if s < 0 || base+t.Segment.Start < s {
						s = base + t.Segment.Start
					}
					if base+t.Segment.Stop > e {
						e = base + t.Segment.Stop
					}
				}
				return ast.WalkContinue, nil
			})
			if s >= 0 {
				tables = append(tables, span{s, e})
			}
		case *ast.Heading:
			ls := n.Lines()
			if ls.Len() == 0 {
				break
			}
			var parts []string
			for i := 0; i < ls.Len(); i++ {
				seg := ls.At(i)
				if t := strings.TrimSpace(string(seg.Value(body))); t != "" {
					parts = append(parts, t)
				}
			}
			if len(parts) == 0 {
				break
			}
			headings = append(headings, Heading{
				Level: v.Level,
				Text:  strings.Join(parts, " "),
				Line:  lines.line(base + ls.At(0).Start),
			})
		}
		return ast.WalkContinue, nil
	})
	return newRanges(code), newRanges(tables), headings
}

func scanLinks(content []byte, base int, code ranges, lines lineIndex) []Link {
	var out []Link
	for _, m := range linkRe.FindAllSubmatchIndex(content[base:], -1) {
		s, e := base+m[0], base+m[1]
		if code.overlaps(s, e) {
			continue
		}
		inner := string(content[base+m[2] : base+m[3]])
		if strings.TrimSpace(inner) == "" {
			continue
		}
		target, frag, alias, esc := SplitTarget(inner)
		out = append(out, Link{
			Line: lines.line(s), Start: s, End: e, Raw: string(content[s:e]),
			Target: target, Fragment: frag, Alias: alias,
			Embed: content[s] == '!', EscapedPipe: esc,
		})
	}
	return out
}

func scanBlockIDs(body []byte, base int, code ranges, lines lineIndex) []Block {
	var out []Block
	for pos := 0; pos < len(body); {
		end, next := nextLine(body, pos)
		line := trimCR(body[pos:end])
		if m := blockRe.FindSubmatchIndex(line); m != nil && !code.contains(base+pos+m[2]-1) {
			out = append(out, Block{ID: string(line[m[2]:m[3]]), Line: lines.line(base + pos)})
		}
		pos = next
	}
	return out
}

func scanInlineTags(body []byte, base int, code, tables, links ranges) []string {
	skip := []span(nil)
	for _, m := range mdLinkDestRe.FindAllSubmatchIndex(body, -1) {
		skip = append(skip, span{base + m[0] + 1, base + m[1]}) // "(" .. ")"
	}
	for _, m := range urlRe.FindAllIndex(body, -1) {
		skip = append(skip, span{base + m[0], base + m[1]})
	}
	skip = append(skip, links...)
	skipR := newRanges(skip)

	var out []string
	prevEnd := -1 // end of the previous tag candidate with a valid start (tag chaining)
	for _, m := range tagRe.FindAllSubmatchIndex(body, -1) {
		hash := m[0]
		if code.contains(base+hash) || skipR.contains(base+hash) {
			continue
		}
		delim, ok := tagMayStart(body, hash, prevEnd, tables.contains(base+hash))
		if !ok {
			continue
		}
		tag := string(body[m[2]:m[3]])
		switch {
		case delim != "" && delim[0] == '_':
			// Closing underscores of "_#tag_" belong to the emphasis, not the tag;
			// a closer longer than the opener leaves the span unmatched.
			trimmed := strings.TrimRight(tag, "_")
			if len(tag)-len(trimmed) > len(delim) {
				continue
			}
			tag = strings.TrimSuffix(tag, strings.Repeat("_", min(len(tag)-len(trimmed), len(delim))))
		case delim != "" && delim[0] == '*':
			run := 0
			for m[3]+run < len(body) && body[m[3]+run] == '*' {
				run++
			}
			if run > len(delim) {
				continue
			}
		}
		if tag == "" || strings.Trim(tag, "0123456789") == "" { // numeric-only is not a tag, nor does it chain
			continue
		}
		prevEnd = m[1]
		out = append(out, tag)
	}
	return out
}

// tagMayStart reports whether the '#' at body[hash] may begin a tag. It
// follows Obsidian: line start or whitespace, chaining right after a tag, a
// table cell start, right after '[', right after the opener of an emphasis-like
// span that closes later on the same line, or right after an HTML tag. For the
// emphasis case it returns the opening delimiter.
func tagMayStart(body []byte, hash, prevEnd int, inTable bool) (delim string, ok bool) {
	if hash == 0 || hash == prevEnd {
		return "", true
	}
	switch prev := body[hash-1]; prev {
	case ' ', '\t', '\n', '\r', '\f':
		return "", true
	case '[':
		// The bracket must be closed later on the line.
		return "", bytes.IndexByte(body[hash:lineEnd(body, hash)], ']') >= 0
	case '|':
		return "", inTable
	case '>':
		ls := bytes.LastIndexByte(body[:hash], '\n') + 1
		return "", htmlTagEndRe.Match(body[ls:hash])
	case '*', '_', '~', '=', '%':
		n := 0
		for n < hash && body[hash-1-n] == prev {
			n++
		}
		switch {
		case (prev == '*' || prev == '_') && n <= 3, n == 2 && prev != '*' && prev != '_':
		default:
			return "", false
		}
		if prev == '_' && n < hash && isWordRune(body[:hash-n]) {
			return "", false // intraword underscore cannot open emphasis
		}
		delim = string(bytes.Repeat([]byte{prev}, n))
		// An unclosed %% comment runs to the end of the document.
		if prev != '%' && !closesLater(body[hash:lineEnd(body, hash)], delim) {
			return "", false
		}
		return delim, true
	}
	return "", false
}

// lineEnd returns the offset of the newline ending the line containing off,
// or len(body).
func lineEnd(body []byte, off int) int {
	if i := bytes.IndexByte(body[off:], '\n'); i >= 0 {
		return off + i
	}
	return len(body)
}

// isWordRune reports whether b ends with a letter or digit.
func isWordRune(b []byte) bool {
	r, _ := utf8.DecodeLastRune(b)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// closesLater reports whether line contains the closing form of delim. An
// underscore run only closes when not followed by an alphanumeric character.
func closesLater(line []byte, delim string) bool {
	if delim[0] == '_' {
		delim = "_" // a shorter closing run still pairs with a longer opener
	}
	for off := 0; ; {
		i := bytes.Index(line[off:], []byte(delim))
		if i < 0 {
			return false
		}
		end := off + i + len(delim)
		if delim[0] != '_' {
			return true
		}
		if end >= len(line) {
			return true
		}
		if r, _ := utf8.DecodeRune(line[end:]); !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return true
		}
		off = off + i + 1
	}
}

// frontmatterStrings collects string values of the given keys (list or single
// value), trimmed, empties dropped. With splitTags, single strings are split
// on commas and whitespace and a leading '#' is removed.
// frontmatterAliases returns the string aliases from "aliases" then "alias".
// Like Obsidian, only string values count: numbers, booleans and other
// non-string items are ignored (Obsidian 1.15.1 drops `aliases: [1063001]`).
func frontmatterAliases(fm map[string]any) []string {
	var out []string
	add := func(v any) {
		if s, ok := v.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	for _, k := range []string{"aliases", "alias"} {
		switch v := fm[k].(type) {
		case []any:
			for _, it := range v {
				add(it)
			}
		default:
			add(v)
		}
	}
	return out
}

func frontmatterStrings(fm map[string]any, splitTags bool, keys ...string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if splitTags {
			s = strings.TrimLeft(s, "#")
		}
		if s != "" {
			out = append(out, s)
		}
	}
	for _, k := range keys {
		switch v := fm[k].(type) {
		case nil:
		case string:
			if splitTags {
				for _, part := range tagSplitRe.Split(v, -1) {
					add(part)
				}
			} else {
				add(v)
			}
		case []any:
			for _, it := range v {
				if it != nil {
					add(fmt.Sprint(it))
				}
			}
		default:
			add(fmt.Sprint(v))
		}
	}
	return out
}

func dedupeFold(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		k := strings.ToLower(s)
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	return out
}

// SplitTarget splits the inside of a wikilink ("dir/note#frag|alias", with
// `\|` tolerated) into target, fragment, alias and whether the pipe was escaped.
// Exposed so link texts given by callers resolve the same way as parsed links.
func SplitTarget(inner string) (target, fragment, alias string, escapedPipe bool) {
	left := inner
	if i := strings.Index(inner, `\|`); i >= 0 {
		left, alias, escapedPipe = inner[:i], inner[i+2:], true
	} else if i := strings.IndexByte(inner, '|'); i >= 0 {
		left, alias = inner[:i], inner[i+1:]
	}
	target = left
	if i := strings.IndexByte(left, '#'); i >= 0 {
		target, fragment = left[:i], left[i+1:]
	}
	target = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(target), `\`))
	return target, strings.TrimSpace(fragment), strings.TrimSpace(alias), escapedPipe
}

// taskRe matches a checkbox list item: optional blockquote markers and
// indentation, a bullet or ordered marker, one space, "[c]" with exactly one
// character c, then a space or the end of the line.
var taskRe = regexp.MustCompile(`^(?:[ \t]*>)*[ \t]*(?:[-*+]|\d+[.)]) \[([^\n])\](?: (.*))?$`)

// scanTasks finds checkbox items in the body, skipping code blocks.
func scanTasks(content []byte, base int, code ranges, lines lineIndex) []Task {
	var out []Task
	for pos := base; pos < len(content); {
		end, next := nextLine(content, pos)
		if !code.contains(pos) {
			line := string(trimCR(content[pos:end]))
			if m := taskRe.FindStringSubmatch(line); m != nil {
				out = append(out, Task{Line: lines.line(pos), Status: m[1], Text: strings.TrimSpace(m[2])})
			}
		}
		pos = next
	}
	return out
}

// decodeFrontmatter decodes a YAML mapping into map[string]any. Unlike a
// direct decode it accepts mapping and sequence keys (template placeholders
// such as "{{date}}" parse as mapping keys) and turns them into strings the
// way Obsidian does. Duplicate keys are an error.
func decodeFrontmatter(raw string) (map[string]any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		// Obsidian accepts an empty key written as a bare ": value" line;
		// yaml.v3 does not. Retry once with those keys made explicit.
		fixed := emptyKeyLine.ReplaceAllString(raw, `"":$1`)
		if fixed == raw {
			return nil, err
		}
		doc = yaml.Node{}
		if err2 := yaml.Unmarshal([]byte(fixed), &doc); err2 != nil {
			return nil, err
		}
	}
	if doc.Kind == 0 { // empty document
		return map[string]any{}, nil
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	root = resolveAlias(root)
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return map[string]any{}, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("frontmatter is not a mapping (line %d)", root.Line)
	}
	v, err := convertYAML(root, 0)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

var emptyKeyLine = regexp.MustCompile(`(?m)^:([ \t]|$)`)

const maxYAMLDepth = 200

func resolveAlias(n *yaml.Node) *yaml.Node {
	for i := 0; n.Kind == yaml.AliasNode && n.Alias != nil && i < maxYAMLDepth; i++ {
		n = n.Alias
	}
	return n
}

func convertYAML(n *yaml.Node, depth int) (any, error) {
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("yaml nesting too deep")
	}
	n = resolveAlias(n)
	switch n.Kind {
	case yaml.ScalarNode:
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := convertYAML(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		seen := make(map[string]bool, len(n.Content)/2)
		var merged []*yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, vn := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
				merged = append(merged, resolveAlias(vn))
				continue
			}
			key := yamlKeyString(k, depth+1)
			if seen[key] {
				return nil, fmt.Errorf("yaml: line %d: mapping key %q already defined", k.Line, key)
			}
			seen[key] = true
			v, err := convertYAML(vn, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		// Merge keys fill only keys the mapping does not define itself.
		for _, m := range merged {
			srcs := []*yaml.Node{m}
			if m.Kind == yaml.SequenceNode {
				srcs = m.Content
			}
			for _, src := range srcs {
				mv, err := convertYAML(src, depth+1)
				if err != nil {
					return nil, err
				}
				if mm, ok := mv.(map[string]any); ok {
					for k, v := range mm {
						if !seen[k] {
							if _, dup := out[k]; !dup {
								out[k] = v
							}
						}
					}
				}
			}
		}
		return out, nil
	}
	return nil, nil
}

// yamlKeyString renders a mapping key as Obsidian does: scalars as their
// text (null as ""), mappings as "{ k, k: v }" and sequences as "[ a, b ]".
func yamlKeyString(n *yaml.Node, depth int) string {
	n = resolveAlias(n)
	if depth > maxYAMLDepth {
		return ""
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return ""
		}
		return n.Value
	case yaml.SequenceNode:
		parts := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			parts = append(parts, yamlKeyString(c, depth+1))
		}
		return "[ " + strings.Join(parts, ", ") + " ]"
	case yaml.MappingNode:
		parts := make([]string, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := yamlKeyString(n.Content[i], depth+1), resolveAlias(n.Content[i+1])
			if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
				parts = append(parts, k)
			} else {
				parts = append(parts, k+": "+yamlKeyString(v, depth+1))
			}
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	return ""
}
