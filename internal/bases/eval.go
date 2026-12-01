package bases

import (
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Link is one outgoing link of a file.
type Link struct {
	Target   string // link text as written, without fragment or alias
	Resolved string // vault path the link points to; "" when unresolved
}

// File is a vault file as the evaluator sees it. Non-markdown files have no
// Frontmatter, Tags or Links.
type File struct {
	Path        string // slash-separated, relative to the vault root
	Size        int64
	MTime       time.Time
	CTime       time.Time // zero: the modification time is used
	Frontmatter map[string]any
	Tags        []string // without '#'
	Links       func() []Link
}

// nsVal is the value of the bare names file, note and formula.
type nsVal string

// evalCtx evaluates expressions for one file.
type evalCtx struct {
	q        *query
	f        *File
	err      error
	formulas map[string]any // memoised formula values for this file
	stack    []string       // formulas being evaluated, for cycle detection
}

func (c *evalCtx) fail(format string, args ...any) any {
	if c.err == nil {
		c.err = fmt.Errorf(format, args...)
	}
	return nil
}

func (c *evalCtx) eval(n node) any {
	if c.err != nil {
		return nil
	}
	switch n := n.(type) {
	case *litNode:
		return n.v
	case *identNode:
		switch n.name {
		case "file", "note", "formula":
			return nsVal(n.name)
		}
		return c.note(n.name)
	case *memberNode:
		return c.member(c.eval(n.obj), n.name)
	case *indexNode:
		obj, idx := c.eval(n.obj), c.eval(n.idx)
		switch k := idx.(type) {
		case string:
			return c.member(obj, k)
		case float64:
			if l, ok := obj.([]any); ok && k >= 0 && int(k) < len(l) && k == math.Trunc(k) {
				return l[int(k)]
			}
		}
		return nil
	case *unaryNode:
		x := c.eval(n.x)
		if n.op == "!" {
			return !truthy(x)
		}
		if f, ok := x.(float64); ok {
			return -f
		}
		return nil
	case *binaryNode:
		return c.binary(n)
	case *callNode:
		return c.call(n)
	}
	return nil
}

func (c *evalCtx) note(name string) any {
	if c.f.Frontmatter == nil {
		return nil
	}
	return normalize(c.f.Frontmatter[name])
}

func (c *evalCtx) member(obj any, name string) any {
	switch o := obj.(type) {
	case nsVal:
		switch o {
		case "file":
			return c.fileProp(name)
		case "note":
			return c.note(name)
		default:
			return c.formula(name)
		}
	case string:
		if name == "length" {
			return float64(utf8.RuneCountInString(o))
		}
	case []any:
		if name == "length" {
			return float64(len(o))
		}
	case nil:
		if name == "length" {
			return float64(0)
		}
	}
	return nil
}

func (c *evalCtx) fileProp(name string) any {
	f := c.f
	switch name {
	case "name", "basename":
		b := path.Base(f.Path)
		return strings.TrimSuffix(b, path.Ext(b))
	case "path":
		return f.Path
	case "folder":
		if d := path.Dir(f.Path); d != "." {
			return d
		}
		return ""
	case "ext":
		return strings.TrimPrefix(path.Ext(f.Path), ".")
	case "size":
		return float64(f.Size)
	case "mtime":
		return f.MTime
	case "ctime":
		if f.CTime.IsZero() {
			return f.MTime
		}
		return f.CTime
	case "tags":
		out := make([]any, len(f.Tags))
		for i, t := range f.Tags {
			out[i] = "#" + t
		}
		return out
	case "links":
		var out []any
		if f.Links != nil {
			for _, l := range f.Links() {
				out = append(out, linkText(l))
			}
		}
		return out
	}
	return c.fail("unsupported: file.%s", name)
}

func linkText(l Link) string {
	if l.Resolved != "" {
		return l.Resolved
	}
	return l.Target
}

func (c *evalCtx) formula(name string) any {
	if v, ok := c.formulas[name]; ok {
		return v
	}
	e, err := c.q.formula(name)
	if err != nil {
		return c.fail("%v", err)
	}
	for _, s := range c.stack {
		if s == name {
			return c.fail("formula %q refers to itself", name)
		}
	}
	c.stack = append(c.stack, name)
	v := c.eval(e.root)
	c.stack = c.stack[:len(c.stack)-1]
	if c.err == nil {
		c.formulas[name] = v
	}
	return v
}

func (c *evalCtx) binary(n *binaryNode) any {
	switch n.op {
	case "&&":
		return truthy(c.eval(n.l)) && truthy(c.eval(n.r))
	case "||":
		return truthy(c.eval(n.l)) || truthy(c.eval(n.r))
	}
	l, r := c.eval(n.l), c.eval(n.r)
	switch n.op {
	case "==":
		return equal(l, r)
	case "!=":
		return !equal(l, r)
	case ">", "<", ">=", "<=":
		cmp, ok := compare(l, r)
		if !ok {
			return false
		}
		switch n.op {
		case ">":
			return cmp > 0
		case "<":
			return cmp < 0
		case ">=":
			return cmp >= 0
		}
		return cmp <= 0
	case "+":
		_, lStr := l.(string)
		_, rStr := r.(string)
		if lStr || rStr {
			if l == nil || r == nil {
				return nil
			}
			return render(l) + render(r)
		}
	}
	if lt, ok := l.(time.Time); ok && n.op == "-" {
		if rt, ok := r.(time.Time); ok {
			return float64(lt.Sub(rt).Milliseconds())
		}
		return nil
	}
	lf, lok := l.(float64)
	rf, rok := r.(float64)
	if !lok || !rok {
		return nil
	}
	switch n.op {
	case "+":
		return lf + rf
	case "-":
		return lf - rf
	case "*":
		return lf * rf
	case "/":
		if rf == 0 {
			return nil
		}
		return lf / rf
	case "%":
		if rf == 0 {
			return nil
		}
		return math.Mod(lf, rf)
	}
	return nil
}

func (c *evalCtx) call(n *callNode) any {
	switch fn := n.fn.(type) {
	case *identNode:
		return c.global(fn.name, n.args)
	case *memberNode:
		recv := c.eval(fn.obj)
		args := make([]any, len(n.args))
		for i, a := range n.args {
			args[i] = c.eval(a)
		}
		if ns, ok := recv.(nsVal); ok && ns == "file" {
			return c.fileMethod(fn.name, args)
		}
		return method(recv, fn.name, args)
	}
	return nil
}

func (c *evalCtx) global(name string, argNodes []node) any {
	if name == "if" {
		if len(argNodes) < 2 || len(argNodes) > 3 {
			return c.fail("if() takes 2 or 3 arguments")
		}
		if truthy(c.eval(argNodes[0])) {
			return c.eval(argNodes[1])
		}
		if len(argNodes) == 3 {
			return c.eval(argNodes[2])
		}
		return nil
	}
	args := make([]any, len(argNodes))
	for i, a := range argNodes {
		args[i] = c.eval(a)
	}
	switch name {
	case "now":
		return c.q.now
	case "today":
		n := c.q.now
		return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
	case "date":
		if len(args) == 1 {
			switch v := args[0].(type) {
			case string:
				if t, ok := parseDate(v); ok {
					return t
				}
			case time.Time:
				return v
			}
		}
		return nil
	case "number":
		if len(args) != 1 {
			return c.fail("number() takes 1 argument")
		}
		switch v := args[0].(type) {
		case float64:
			return v
		case bool:
			if v {
				return 1.0
			}
			return 0.0
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f
			}
		}
		return nil
	}
	return c.fail("unsupported function %s()", name)
}

func (c *evalCtx) fileMethod(name string, args []any) any {
	arg := func(i int) (string, bool) {
		if i < len(args) {
			s, ok := args[i].(string)
			return s, ok
		}
		return "", false
	}
	f := c.f
	switch name {
	case "hasTag":
		for i := range args {
			t, ok := arg(i)
			if !ok {
				continue
			}
			t = strings.ToLower(strings.TrimPrefix(t, "#"))
			for _, have := range f.Tags {
				h := strings.ToLower(have)
				if h == t || strings.HasPrefix(h, t+"/") {
					return true
				}
			}
		}
		return false
	case "inFolder":
		want, ok := arg(0)
		if !ok {
			return false
		}
		want = strings.ToLower(strings.Trim(want, "/"))
		folder := ""
		if d := path.Dir(f.Path); d != "." {
			folder = strings.ToLower(d)
		}
		return want == "" || folder == want || strings.HasPrefix(folder, want+"/")
	case "hasLink":
		want, ok := arg(0)
		if !ok || f.Links == nil {
			return false
		}
		want = normalizeLinkArg(want)
		for _, l := range f.Links() {
			if linkMatches(l, want) {
				return true
			}
		}
		return false
	case "hasProperty":
		p, ok := arg(0)
		if !ok {
			return false
		}
		_, has := f.Frontmatter[p]
		return has
	}
	return c.fail("unsupported method file.%s()", name)
}

// normalizeLinkArg turns "[[a/b#h|x]]" or "a/b.md" into a lowercase target.
func normalizeLinkArg(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "[["), "]]")
	if i := strings.IndexAny(s, "|#"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func linkMatches(l Link, want string) bool {
	if want == "" {
		return false
	}
	cands := []string{l.Target, l.Resolved}
	for _, c := range cands {
		c = strings.ToLower(c)
		if c == "" {
			continue
		}
		if c == want || strings.TrimSuffix(c, ".md") == strings.TrimSuffix(want, ".md") {
			return true
		}
	}
	if l.Resolved != "" {
		b := strings.ToLower(path.Base(l.Resolved))
		return b == want || strings.TrimSuffix(b, path.Ext(b)) == want
	}
	return false
}

// method implements the string and list methods. Calls on a missing value or
// with the wrong argument types yield null (isEmpty on null is true).
func method(recv any, name string, args []any) any {
	arg0 := func() any {
		if len(args) > 0 {
			return args[0]
		}
		return nil
	}
	switch r := recv.(type) {
	case string:
		switch name {
		case "contains":
			if s, ok := arg0().(string); ok {
				return strings.Contains(r, s)
			}
		case "startsWith":
			if s, ok := arg0().(string); ok {
				return strings.HasPrefix(r, s)
			}
		case "endsWith":
			if s, ok := arg0().(string); ok {
				return strings.HasSuffix(r, s)
			}
		case "lower":
			return strings.ToLower(r)
		case "upper":
			return strings.ToUpper(r)
		case "isEmpty":
			return r == ""
		}
	case []any:
		switch name {
		case "contains":
			for _, e := range r {
				if equal(e, arg0()) {
					return true
				}
			}
			return false
		case "isEmpty":
			return len(r) == 0
		}
	case nil:
		if name == "isEmpty" {
			return true
		}
	}
	return nil
}
