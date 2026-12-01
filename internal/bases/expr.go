package bases

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---- AST ----

type node interface{}

type (
	litNode    struct{ v any }
	identNode  struct{ name string }
	memberNode struct {
		obj  node
		name string
	}
	indexNode struct{ obj, idx node }
	callNode  struct {
		fn   node
		args []node
	}
	unaryNode struct {
		op string
		x  node
	}
	binaryNode struct {
		op   string
		l, r node
	}
)

// Expr is a parsed expression.
type Expr struct {
	src  string
	root node
}

// String returns the source text of the expression.
func (e *Expr) String() string { return e.src }

var (
	globalFuncs  = map[string]bool{"number": true, "now": true, "today": true, "date": true, "if": true}
	valueMethods = map[string]bool{
		"contains": true, "startsWith": true, "endsWith": true,
		"lower": true, "upper": true, "isEmpty": true,
	}
	fileMethods = map[string]bool{"hasTag": true, "inFolder": true, "hasLink": true, "hasProperty": true}
	fileProps   = map[string]bool{
		"name": true, "basename": true, "path": true, "folder": true, "ext": true,
		"size": true, "mtime": true, "ctime": true, "tags": true, "links": true,
	}
)

// ParseExpr parses one expression. Errors name the offending construct and
// quote the expression.
func ParseExpr(src string) (*Expr, error) {
	p := &parser{src: src}
	if err := p.lex(); err != nil {
		return nil, err
	}
	if len(p.toks) == 1 {
		return nil, p.errorf(0, "empty expression")
	}
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, p.errorf(t.pos, "unexpected %q", t.text)
	}
	if err := validate(n); err != nil {
		return nil, fmt.Errorf("expression %q: %w", src, err)
	}
	return &Expr{src: src, root: n}, nil
}

// validate rejects constructs outside the supported subset so that evaluation
// never has to guess.
func validate(n node) error {
	switch n := n.(type) {
	case *litNode:
	case *identNode:
		if n.name == "this" {
			return fmt.Errorf("unsupported: %q", n.name)
		}
	case *memberNode:
		if id, ok := n.obj.(*identNode); ok && id.name == "file" {
			if !fileProps[n.name] {
				return fmt.Errorf("unsupported: file.%s", n.name)
			}
			return nil
		}
		if n.name != "length" {
			if id, ok := n.obj.(*identNode); ok && (id.name == "note" || id.name == "formula") {
				return nil
			}
			return fmt.Errorf("unsupported: property or method .%s", n.name)
		}
		return validate(n.obj)
	case *indexNode:
		if err := validate(n.obj); err != nil {
			return err
		}
		return validate(n.idx)
	case *callNode:
		switch fn := n.fn.(type) {
		case *identNode:
			if !globalFuncs[fn.name] {
				return fmt.Errorf("unsupported function %s()", fn.name)
			}
		case *memberNode:
			if id, ok := fn.obj.(*identNode); ok && id.name == "file" {
				if !fileMethods[fn.name] {
					return fmt.Errorf("unsupported method file.%s()", fn.name)
				}
			} else {
				if !valueMethods[fn.name] {
					return fmt.Errorf("unsupported method .%s()", fn.name)
				}
				if err := validate(fn.obj); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unsupported call target")
		}
		for _, a := range n.args {
			if err := validate(a); err != nil {
				return err
			}
		}
	case *unaryNode:
		return validate(n.x)
	case *binaryNode:
		if err := validate(n.l); err != nil {
			return err
		}
		return validate(n.r)
	}
	return nil
}

// ---- lexer ----

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tNumber
	tString
	tOp
)

type token struct {
	kind tokKind
	text string // identifier, operator, or decoded string
	num  float64
	pos  int // byte offset in the source
}

type parser struct {
	src  string
	toks []token
	i    int
}

func (p *parser) errorf(pos int, format string, args ...any) error {
	return fmt.Errorf("expression %q: %s (at offset %d)", p.src, fmt.Sprintf(format, args...), pos)
}

func (p *parser) lex() error {
	s := p.src
	i := 0
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case unicode.IsSpace(r):
			i += w
		case r == '"' || r == '\'':
			var b strings.Builder
			j := i + 1
			closed := false
			for j < len(s) {
				c := s[j]
				if c == '\\' && j+1 < len(s) {
					switch s[j+1] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[j+1])
					}
					j += 2
					continue
				}
				if c == byte(r) {
					closed = true
					j++
					break
				}
				b.WriteByte(c)
				j++
			}
			if !closed {
				return p.errorf(i, "unterminated string")
			}
			p.toks = append(p.toks, token{kind: tString, text: b.String(), pos: i})
			i = j
		case r >= '0' && r <= '9':
			j := i
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.') {
				j++
			}
			f, err := strconv.ParseFloat(s[i:j], 64)
			if err != nil {
				return p.errorf(i, "bad number %q", s[i:j])
			}
			p.toks = append(p.toks, token{kind: tNumber, text: s[i:j], num: f, pos: i})
			i = j
		case r == '_' || r == '$' || unicode.IsLetter(r):
			j := i
			for j < len(s) {
				c, cw := utf8.DecodeRuneInString(s[j:])
				if c == '_' || c == '$' || unicode.IsLetter(c) || unicode.IsDigit(c) {
					j += cw
					continue
				}
				break
			}
			p.toks = append(p.toks, token{kind: tIdent, text: s[i:j], pos: i})
			i = j
		default:
			two := ""
			if i+1 < len(s) {
				two = s[i : i+2]
			}
			switch two {
			case "==", "!=", ">=", "<=", "&&", "||":
				p.toks = append(p.toks, token{kind: tOp, text: two, pos: i})
				i += 2
				continue
			case "=>":
				return p.errorf(i, "arrow functions are not supported")
			}
			switch r {
			case '(', ')', '[', ']', ',', '.', '!', '>', '<', '+', '-', '*', '/', '%':
				p.toks = append(p.toks, token{kind: tOp, text: string(r), pos: i})
				i += w
			case '=':
				return p.errorf(i, "unexpected '=' (use ==)")
			default:
				return p.errorf(i, "unsupported character %q", string(r))
			}
		}
	}
	p.toks = append(p.toks, token{kind: tEOF, pos: len(s)})
	return nil
}

// ---- parser ----

func (p *parser) peek() token { return p.toks[p.i] }

func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *parser) isOp(op string) bool {
	t := p.peek()
	return t.kind == tOp && t.text == op
}

func (p *parser) binary(sub func() (node, error), ops ...string) (node, error) {
	l, err := sub()
	if err != nil {
		return nil, err
	}
	for {
		matched := ""
		for _, op := range ops {
			if p.isOp(op) {
				matched = op
				break
			}
		}
		if matched == "" {
			return l, nil
		}
		p.next()
		r, err := sub()
		if err != nil {
			return nil, err
		}
		l = &binaryNode{op: matched, l: l, r: r}
	}
}

func (p *parser) parseOr() (node, error)  { return p.binary(p.parseAnd, "||") }
func (p *parser) parseAnd() (node, error) { return p.binary(p.parseEq, "&&") }
func (p *parser) parseEq() (node, error)  { return p.binary(p.parseCmp, "==", "!=") }
func (p *parser) parseCmp() (node, error) { return p.binary(p.parseAdd, ">=", "<=", ">", "<") }
func (p *parser) parseAdd() (node, error) { return p.binary(p.parseMul, "+", "-") }
func (p *parser) parseMul() (node, error) { return p.binary(p.parseUnary, "*", "/", "%") }

func (p *parser) parseUnary() (node, error) {
	if p.isOp("!") || p.isOp("-") {
		op := p.next().text
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &unaryNode{op: op, x: x}, nil
	}
	return p.parsePostfix()
}

func (p *parser) parsePostfix() (node, error) {
	n, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.isOp("."):
			p.next()
			t := p.next()
			if t.kind != tIdent {
				return nil, p.errorf(t.pos, "expected a name after '.'")
			}
			n = &memberNode{obj: n, name: t.text}
		case p.isOp("["):
			p.next()
			idx, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if !p.isOp("]") {
				return nil, p.errorf(p.peek().pos, "expected ']'")
			}
			p.next()
			n = &indexNode{obj: n, idx: idx}
		case p.isOp("("):
			p.next()
			var args []node
			for !p.isOp(")") {
				a, err := p.parseOr()
				if err != nil {
					return nil, err
				}
				args = append(args, a)
				if p.isOp(",") {
					p.next()
					continue
				}
				if !p.isOp(")") {
					return nil, p.errorf(p.peek().pos, "expected ',' or ')'")
				}
			}
			p.next()
			n = &callNode{fn: n, args: args}
		default:
			return n, nil
		}
	}
}

func (p *parser) parsePrimary() (node, error) {
	t := p.next()
	switch t.kind {
	case tNumber:
		return &litNode{v: t.num}, nil
	case tString:
		return &litNode{v: t.text}, nil
	case tIdent:
		switch t.text {
		case "true":
			return &litNode{v: true}, nil
		case "false":
			return &litNode{v: false}, nil
		case "null":
			return &litNode{v: nil}, nil
		}
		return &identNode{name: t.text}, nil
	case tOp:
		switch t.text {
		case "(":
			n, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if !p.isOp(")") {
				return nil, p.errorf(p.peek().pos, "expected ')'")
			}
			p.next()
			return n, nil
		case "[":
			return nil, p.errorf(t.pos, "list literals are not supported")
		case "/":
			return nil, p.errorf(t.pos, "regular expressions are not supported")
		}
	}
	if t.kind == tEOF {
		return nil, p.errorf(t.pos, "unexpected end of expression")
	}
	return nil, p.errorf(t.pos, "unexpected %q", t.text)
}
