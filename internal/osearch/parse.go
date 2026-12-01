package osearch

import (
	"fmt"
	"strings"
	"unicode"
)

const maxDepth = 32

// Query is a parsed search query.
type Query struct {
	root node
}

// Parse parses an Obsidian search query. Errors are *SyntaxError.
func Parse(q string) (*Query, error) {
	p := &parser{src: []rune(q)}
	n, err := p.parseTop()
	if err != nil {
		return nil, err
	}
	return &Query{root: n}, nil
}

type parser struct {
	src   []rune
	pos   int
	base  int // offset of src[0] in the original query, for sub-parsers
	depth int
}

func (p *parser) errAt(pos int, format string, args ...any) error {
	return &SyntaxError{Pos: p.base + pos + 1, Msg: fmt.Sprintf(format, args...)}
}

func (p *parser) eof() bool { return p.pos >= len(p.src) }

func (p *parser) skipSpace() {
	for !p.eof() && unicode.IsSpace(p.src[p.pos]) {
		p.pos++
	}
}

// parseTop parses a whole query (or property value) and requires all input
// to be consumed.
func (p *parser) parseTop() (node, error) {
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if !p.eof() {
		return nil, p.errAt(p.pos, "unbalanced parenthesis: unexpected ')'")
	}
	return n, nil
}

// atOR reports whether the next token is the keyword OR.
func (p *parser) atOR() bool {
	if p.pos+1 >= len(p.src) || p.src[p.pos] != 'O' || p.src[p.pos+1] != 'R' {
		return false
	}
	if p.pos+2 == len(p.src) {
		return true
	}
	c := p.src[p.pos+2]
	return unicode.IsSpace(c) || c == '('
}

func (p *parser) parseOr() (node, error) {
	var alts []node
	for {
		n, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		alts = append(alts, n)
		p.skipSpace()
		if !p.atOR() {
			break
		}
		p.pos += 2
	}
	if len(alts) == 1 {
		return alts[0], nil
	}
	return orNode(alts), nil
}

func (p *parser) parseAnd() (node, error) {
	var items []node
	for {
		p.skipSpace()
		if p.eof() || p.src[p.pos] == ')' || p.atOR() {
			break
		}
		n, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	switch len(items) {
	case 0:
		return nil, p.errAt(p.pos, "expected a search term")
	case 1:
		return items[0], nil
	}
	return andNode(items), nil
}

func (p *parser) parseUnary() (node, error) {
	if p.src[p.pos] == '-' {
		start := p.pos
		p.pos++
		if p.eof() || unicode.IsSpace(p.src[p.pos]) || p.src[p.pos] == ')' {
			return nil, p.errAt(start, "'-' must be followed by a term to negate")
		}
		n, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notNode{n}, nil
	}
	return p.parsePrimary()
}

func (p *parser) parsePrimary() (node, error) {
	switch p.src[p.pos] {
	case '(':
		return p.parseGroup()
	case '"':
		return p.parsePhrase()
	case '/':
		return p.parseRegex()
	case '[':
		return p.parseProperty()
	}
	if name, ok := p.operatorAt(); ok {
		return p.parseOperator(name)
	}
	return p.parseWord()
}

func (p *parser) parseGroup() (node, error) {
	open := p.pos
	if p.depth >= maxDepth {
		return nil, p.errAt(p.pos, "query is nested too deeply")
	}
	p.depth++
	defer func() { p.depth-- }()
	p.pos++
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.eof() {
		return nil, p.errAt(open, "unbalanced parenthesis: '(' is never closed")
	}
	p.pos++ // ')': parseOr only stops at ')' or the end
	return n, nil
}

func (p *parser) parsePhrase() (node, error) {
	start := p.pos
	p.pos++
	from := p.pos
	for !p.eof() && p.src[p.pos] != '"' {
		p.pos++
	}
	if p.eof() {
		return nil, p.errAt(start, "unterminated quote")
	}
	text := string(p.src[from:p.pos])
	p.pos++
	if strings.TrimSpace(text) == "" {
		return nil, p.errAt(start, "empty phrase")
	}
	if err := p.requireBoundary(); err != nil {
		return nil, err
	}
	return &termNode{text: text, lower: strings.ToLower(text)}, nil
}

func (p *parser) parseRegex() (node, error) {
	start := p.pos
	p.pos++
	from := p.pos
	inClass := false
	for !p.eof() {
		c := p.src[p.pos]
		if c == '\\' {
			p.pos += 2
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			break
		}
		p.pos++
	}
	if p.pos >= len(p.src) {
		return nil, p.errAt(start, "unterminated regular expression")
	}
	body := string(p.src[from:p.pos])
	p.pos++
	if body == "" {
		return nil, p.errAt(start, "empty regular expression")
	}
	if err := p.requireBoundary(); err != nil {
		return nil, err
	}
	re, err := compileJSRegex(body, p.base+from)
	if err != nil {
		return nil, err
	}
	return &termNode{re: re}, nil
}

// requireBoundary insists a quoted/regex token is followed by a separator.
func (p *parser) requireBoundary() error {
	if p.eof() || unicode.IsSpace(p.src[p.pos]) || p.src[p.pos] == ')' {
		return nil
	}
	return p.errAt(p.pos, "unexpected %q after term", string(p.src[p.pos]))
}

func (p *parser) parseWord() (node, error) {
	from := p.pos
	for !p.eof() && !unicode.IsSpace(p.src[p.pos]) && p.src[p.pos] != ')' {
		p.pos++
	}
	text := string(p.src[from:p.pos])
	return &termNode{text: text, lower: strings.ToLower(text)}, nil
}

var operators = map[string]bool{
	"file": true, "path": true, "content": true,
	"match-case": true, "ignore-case": true,
	"tag":  true,
	"line": true, "block": true, "section": true,
	"task": true, "task-todo": true, "task-done": true,
}

// operatorAt reports whether an operator name followed by ':' starts here.
func (p *parser) operatorAt() (string, bool) {
	i := p.pos
	for i < len(p.src) && (p.src[i] >= 'a' && p.src[i] <= 'z' || p.src[i] == '-') {
		i++
	}
	if i >= len(p.src) || p.src[i] != ':' {
		return "", false
	}
	name := string(p.src[p.pos:i])
	return name, operators[name]
}

func (p *parser) parseOperator(name string) (node, error) {
	start := p.pos
	p.pos += len([]rune(name)) + 1
	if p.eof() || unicode.IsSpace(p.src[p.pos]) || p.src[p.pos] == ')' {
		return nil, p.errAt(start, "operator %s: needs a term, phrase, regular expression or (group)", name)
	}
	if p.src[p.pos] == '[' || p.src[p.pos] == '-' && name != "tag" {
		return nil, p.errAt(p.pos, "operator %s: unexpected %q", name, string(p.src[p.pos]))
	}
	inner, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	switch name {
	case "file":
		return targetNode{targetName, inner}, nil
	case "path":
		return targetNode{targetPath, inner}, nil
	case "content":
		return targetNode{targetContent, inner}, nil
	case "match-case":
		return caseNode{true, inner}, nil
	case "ignore-case":
		return caseNode{false, inner}, nil
	case "tag":
		t, ok := inner.(*termNode)
		if !ok || t.re != nil {
			return nil, p.errAt(start, "operator tag: wants a plain tag name")
		}
		tag := strings.TrimPrefix(strings.TrimSpace(t.lower), "#")
		if tag == "" {
			return nil, p.errAt(start, "operator tag: empty tag name")
		}
		return tagNode{tag}, nil
	case "line":
		return scopeNode{scopeLine, inner}, nil
	case "block":
		return scopeNode{scopeBlock, inner}, nil
	case "section":
		return scopeNode{scopeSection, inner}, nil
	case "task":
		return scopeNode{scopeTask, inner}, nil
	case "task-todo":
		return scopeNode{scopeTaskTodo, inner}, nil
	default: // task-done
		return scopeNode{scopeTaskDone, inner}, nil
	}
}

// parseProperty parses [name] and [name:value]; the value uses the same
// grammar as a query and is matched against the property's text.
func (p *parser) parseProperty() (node, error) {
	start := p.pos
	p.pos++
	from := p.pos
	inQuote := false
	for !p.eof() && (inQuote || p.src[p.pos] != ']') {
		if p.src[p.pos] == '"' {
			inQuote = !inQuote
		}
		p.pos++
	}
	if p.eof() {
		return nil, p.errAt(start, "unterminated property filter: missing ']'")
	}
	inside := p.src[from:p.pos]
	p.pos++
	if err := p.requireBoundary(); err != nil {
		return nil, err
	}
	colon := -1
	for i, c := range inside {
		if c == ':' {
			colon = i
			break
		}
	}
	nameRunes := inside
	if colon >= 0 {
		nameRunes = inside[:colon]
	}
	name := strings.TrimSpace(string(nameRunes))
	if name == "" {
		return nil, p.errAt(start, "empty property name")
	}
	if colon < 0 {
		return propNode{name: name}, nil
	}
	sub := &parser{src: inside[colon+1:], base: p.base + from + colon + 1, depth: p.depth}
	sub.skipSpace()
	if sub.eof() {
		return nil, p.errAt(start, "empty property value")
	}
	val, err := sub.parseTop()
	if err != nil {
		return nil, err
	}
	return propNode{name: name, value: val}, nil
}
