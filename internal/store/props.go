package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Line-oriented editing of frontmatter properties and task checkboxes. The
// edits splice bytes instead of re-serialising the YAML, so comments, key
// order, quoting and line endings of everything else stay as they were.

// lineSpan is the byte range [start,end) of one line including its terminator.
type lineSpan struct{ start, end int }

func splitLines(b []byte) []lineSpan {
	var out []lineSpan
	for pos := 0; pos < len(b); {
		i := bytes.IndexByte(b[pos:], '\n')
		if i < 0 {
			out = append(out, lineSpan{pos, len(b)})
			break
		}
		out = append(out, lineSpan{pos, pos + i + 1})
		pos += i + 1
	}
	return out
}

// text returns the line without its terminator.
func (l lineSpan) text(b []byte) string {
	t := b[l.start:l.end]
	t = bytes.TrimSuffix(t, []byte("\n"))
	t = bytes.TrimSuffix(t, []byte("\r"))
	return string(t)
}

func (l lineSpan) eol(b []byte) string {
	t := b[l.start:l.end]
	switch {
	case bytes.HasSuffix(t, []byte("\r\n")):
		return "\r\n"
	case bytes.HasSuffix(t, []byte("\n")):
		return "\n"
	}
	return ""
}

// frontmatterEnd returns the index of the closing fence line, or -1 when the
// note has no frontmatter. It mirrors the parser used by the index.
func frontmatterEnd(b []byte, ls []lineSpan) int {
	if len(ls) == 0 || ls[0].text(b) != "---" {
		return -1
	}
	for i := 1; i < len(ls); i++ {
		if ls[i].text(b) == "---" {
			return i
		}
	}
	return -1
}

// topLevelKey returns the mapping key declared by a column-0 line.
func topLevelKey(line string) (string, bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
		return "", false
	}
	if line[0] == '-' && (len(line) == 1 || line[1] == ' ' || line[1] == '\t') {
		return "", false
	}
	afterColon := func(i int) bool { return i >= len(line) || line[i] == ' ' || line[i] == '\t' }
	if q := line[0]; q == '"' || q == '\'' {
		end := -1
		for i := 1; i < len(line); i++ {
			if q == '"' && line[i] == '\\' {
				i++
				continue
			}
			if line[i] == q {
				if q == '\'' && i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				end = i
				break
			}
		}
		if end < 0 {
			return "", false
		}
		rest := strings.TrimLeft(line[end+1:], " \t")
		if !strings.HasPrefix(rest, ":") || !afterColon(len(line)-len(rest)+1) {
			return "", false
		}
		var key string
		if err := yaml.Unmarshal([]byte(line[:end+1]), &key); err != nil {
			return "", false
		}
		return key, true
	}
	for i := 0; i < len(line); i++ {
		if line[i] == ':' && afterColon(i+1) {
			return strings.TrimRight(line[:i], " \t"), true
		}
	}
	return "", false
}

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

// keyBlocks returns the line ranges [start,end) of every top-level block for
// name between the fences. A block is the key line plus its continuation
// lines (indented, blank-separated, or column-0 sequence entries); trailing
// blank lines are not part of it.
func keyBlocks(b []byte, ls []lineSpan, closeIdx int, name string) [][2]int {
	var out [][2]int
	for i := 1; i < closeIdx; i++ {
		k, ok := topLevelKey(ls[i].text(b))
		if !ok || k != name {
			continue
		}
		j := i + 1
		for j < closeIdx {
			t := ls[j].text(b)
			if isBlank(t) || t[0] == ' ' || t[0] == '\t' || t == "-" || strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "-\t") {
				j++
				continue
			}
			break
		}
		for j > i+1 && isBlank(ls[j-1].text(b)) {
			j--
		}
		out = append(out, [2]int{i, j})
		i = j - 1
	}
	return out
}

// blockListIndent reports whether the block at lines [start,end) is a block
// sequence (`key:` followed by `- item` lines) and returns the item indent.
func blockListIndent(b []byte, ls []lineSpan, start, end int) (string, bool) {
	key := ls[start].text(b)
	if i := strings.Index(key, ":"); i >= 0 {
		rest := strings.TrimSpace(key[i+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", false
		}
	}
	for i := start + 1; i < end; i++ {
		t := ls[i].text(b)
		trimmed := strings.TrimLeft(t, " \t")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
			return t[:len(t)-len(trimmed)], true
		}
		return "", false
	}
	return "", false
}

// ---- value rendering ----

func badRequest(format string, args ...any) error {
	return api.Errorf(api.CodeBadRequest, format, args...)
}

// validatePropName accepts only keys that YAML writes without quoting.
func validatePropName(name string) error {
	if name == "" {
		return badRequest("property name must not be empty")
	}
	if strings.ContainsAny(name, ":\r\n") {
		return badRequest("property name must not contain ':' or a line break")
	}
	if !utf8.ValidString(name) {
		return badRequest("property name is not valid UTF-8")
	}
	out, err := yaml.Marshal(map[string]any{name: 1})
	if err != nil || string(out) != name+": 1\n" {
		return badRequest("property name %q needs YAML quoting and is not supported", name)
	}
	return nil
}

// scalarValue converts one JSON-like scalar to a type yaml.v3 renders as the
// matching YAML scalar.
func scalarValue(v any) (any, error) {
	switch x := v.(type) {
	case string:
		if !utf8.ValidString(x) {
			return nil, badRequest("value is not valid UTF-8")
		}
		return x, nil
	case bool:
		return x, nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, nil
		}
		f, err := x.Float64()
		if err != nil {
			return nil, badRequest("invalid number %q", x.String())
		}
		return scalarValue(f)
	case float32:
		return scalarValue(float64(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, badRequest("value must be a finite number")
		}
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return int64(x), nil
		}
		return x, nil
	case int, int8, int16, int32, int64:
		return reflect.ValueOf(x).Int(), nil
	case uint, uint8, uint16, uint32:
		return int64(reflect.ValueOf(x).Uint()), nil
	case uint64:
		if x > math.MaxInt64 {
			return float64(x), nil
		}
		return int64(x), nil
	case nil:
		return nil, badRequest("value must not be null")
	}
	return nil, badRequest("value must be a string, number, boolean or a list of those")
}

// normalizeValue returns either a scalar or a list of scalars.
func normalizeValue(v any) (scalar any, list []any, isList bool, err error) {
	if v == nil {
		return nil, nil, false, badRequest("value is required")
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		list = make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			item := rv.Index(i).Interface()
			if ik := reflect.ValueOf(item); item != nil && (ik.Kind() == reflect.Slice || ik.Kind() == reflect.Array || ik.Kind() == reflect.Map) {
				return nil, nil, false, badRequest("lists may only contain strings, numbers and booleans")
			}
			s, err := scalarValue(item)
			if err != nil {
				return nil, nil, false, err
			}
			list = append(list, s)
		}
		return nil, list, true, nil
	}
	s, err := scalarValue(v)
	return s, nil, false, err
}

func marshalYAML(v any) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// flowItem renders one list item the way it must be written inside [...].
func flowItem(v any) (string, error) {
	var n yaml.Node
	if err := n.Encode([]any{v}); err != nil {
		return "", err
	}
	n.Style = yaml.FlowStyle
	out, err := marshalYAML(&n)
	if err != nil {
		return "", err
	}
	out = strings.TrimRight(out, "\n")
	if len(out) < 2 || out[0] != '[' || out[len(out)-1] != ']' || strings.Contains(out, "\n") {
		return "", fmt.Errorf("unexpected YAML rendering %q", out)
	}
	return out[1 : len(out)-1], nil
}

// renderProp returns the lines (newline separated, with a trailing newline)
// that declare name with value. blockIndent non-nil selects block style for
// lists, with that indentation.
func renderProp(name string, value any, blockIndent *string) (string, error) {
	if err := validatePropName(name); err != nil {
		return "", err
	}
	scalar, list, isList, err := normalizeValue(value)
	if err != nil {
		return "", err
	}
	if !isList {
		out, err := marshalYAML(map[string]any{name: scalar})
		if err != nil {
			return "", fmt.Errorf("render property: %w", err)
		}
		return out, nil
	}
	if len(list) == 0 {
		return name + ": []\n", nil
	}
	if blockIndent != nil {
		var sb strings.Builder
		sb.WriteString(name + ":\n")
		for _, it := range list {
			s, err := flowItem(it)
			if err != nil {
				return "", fmt.Errorf("render property: %w", err)
			}
			sb.WriteString(*blockIndent + "- " + s + "\n")
		}
		return sb.String(), nil
	}
	var n yaml.Node
	if err := n.Encode(list); err != nil {
		return "", fmt.Errorf("render property: %w", err)
	}
	n.Style = yaml.FlowStyle
	out, err := marshalYAML(&n)
	if err != nil {
		return "", fmt.Errorf("render property: %w", err)
	}
	return name + ": " + out, nil
}

func withEOL(s, eol string) string {
	if eol == "\n" || eol == "" {
		return s
	}
	return strings.ReplaceAll(s, "\n", eol)
}

// frontmatterParses reports whether the YAML between the fences is valid.
func frontmatterParses(b []byte, ls []lineSpan, closeIdx int) bool {
	var m map[string]any
	raw := b[ls[0].end:ls[closeIdx].start]
	return yaml.Unmarshal(raw, &m) == nil
}

// setProperty returns content with the top-level frontmatter key name set to
// value. Only the bytes of that key's block change.
func setProperty(content []byte, name string, value any) ([]byte, error) {
	ls := splitLines(content)
	closeIdx := frontmatterEnd(content, ls)
	if closeIdx < 0 {
		text, err := renderProp(name, value, nil)
		if err != nil {
			return nil, err
		}
		eol := "\n"
		if len(ls) > 0 && ls[0].eol(content) == "\r\n" {
			eol = "\r\n"
		}
		head := "---" + eol + withEOL(text, eol) + "---" + eol
		return append([]byte(head), content...), nil
	}
	eol := ls[0].eol(content)
	if eol == "" {
		eol = "\n"
	}
	wasValid := frontmatterParses(content, ls, closeIdx)
	var out []byte
	if blocks := keyBlocks(content, ls, closeIdx, name); len(blocks) > 0 {
		s, e := blocks[0][0], blocks[0][1]
		var indent *string
		if ind, ok := blockListIndent(content, ls, s, e); ok {
			indent = &ind
		}
		text, err := renderProp(name, value, indent)
		if err != nil {
			return nil, err
		}
		if le := ls[e-1].eol(content); le != "" {
			eol = le
		}
		out = splice(content, ls[s].start, ls[e-1].end, withEOL(text, eol))
	} else {
		text, err := renderProp(name, value, nil)
		if err != nil {
			return nil, err
		}
		out = splice(content, ls[closeIdx].start, ls[closeIdx].start, withEOL(text, eol))
	}
	if wasValid {
		nls := splitLines(out)
		if ni := frontmatterEnd(out, nls); ni < 0 || !frontmatterParses(out, nls, ni) {
			return nil, badRequest("cannot set %q: the result would not be valid YAML", name)
		}
	}
	return out, nil
}

func splice(b []byte, from, to int, repl string) []byte {
	out := make([]byte, 0, len(b)-(to-from)+len(repl))
	out = append(out, b[:from]...)
	out = append(out, repl...)
	return append(out, b[to:]...)
}

// removeProperty returns content without the top-level frontmatter key name.
// A frontmatter left with no lines is removed together with its fences.
func removeProperty(content []byte, name string) ([]byte, error) {
	if err := validatePropName(name); err != nil {
		return nil, err
	}
	ls := splitLines(content)
	closeIdx := frontmatterEnd(content, ls)
	if closeIdx < 0 {
		return nil, api.Errorf(api.CodeNotFound, "property %q not found: the note has no frontmatter", name)
	}
	blocks := keyBlocks(content, ls, closeIdx, name)
	if len(blocks) == 0 {
		return nil, api.Errorf(api.CodeNotFound, "property %q not found", name)
	}
	var out []byte
	cur := 0
	removed := 0
	for _, bl := range blocks {
		out = append(out, content[cur:ls[bl[0]].start]...)
		cur = ls[bl[1]-1].end
		removed += bl[1] - bl[0]
	}
	out = append(out, content[cur:]...)
	if closeIdx-1-removed == 0 {
		out = content[ls[closeIdx].end:]
		out = append([]byte(nil), out...)
	}
	return out, nil
}

// ---- tasks ----

var taskLineRe = regexp.MustCompile(`^[ \t]*(?:>[ \t]*)*(?:[-*+]|\d{1,9}[.)]) \[([^\]\r\n])\](?: |\r?$)`)

var fenceRe = regexp.MustCompile("^(`{3,}|~{3,})(.*)$")

// setTaskStatus replaces the status character of the task on 1-based line.
func setTaskStatus(content []byte, line int, status string) ([]byte, error) {
	if err := validateTaskStatus(status); err != nil {
		return nil, err
	}
	ls := splitLines(content)
	if line < 1 || line > len(ls) {
		return nil, badRequest("line %d is out of range (the note has %d lines)", line, len(ls))
	}
	first := 0
	if ci := frontmatterEnd(content, ls); ci >= 0 {
		if line-1 <= ci {
			return nil, badRequest("line %d is inside the frontmatter", line)
		}
		first = ci + 1
	}
	// Track fenced code blocks from the start of the body.
	var fenceCh byte
	fenceLen := 0
	for i := first; i < line-1; i++ {
		t := strings.TrimLeft(ls[i].text(content), " \t>")
		m := fenceRe.FindStringSubmatch(t)
		if fenceLen == 0 {
			if m != nil && !(m[1][0] == '`' && strings.Contains(m[2], "`")) {
				fenceCh, fenceLen = m[1][0], len(m[1])
			}
		} else if m != nil && m[1][0] == fenceCh && len(m[1]) >= fenceLen && strings.TrimSpace(m[2]) == "" {
			fenceLen = 0
		}
	}
	if fenceLen > 0 {
		return nil, badRequest("line %d is inside a fenced code block", line)
	}
	l := ls[line-1]
	txt := l.text(content)
	m := taskLineRe.FindStringSubmatchIndex(txt)
	if m == nil {
		return nil, badRequest("line %d is not a checkbox task", line)
	}
	return splice(content, l.start+m[2], l.start+m[3], status), nil
}

func validateTaskStatus(s string) error {
	if utf8.RuneCountInString(s) != 1 || !utf8.ValidString(s) {
		return badRequest("status must be exactly one character")
	}
	if strings.ContainsAny(s, "]\r\n") {
		return badRequest("status must not be ']' or a line break")
	}
	return nil
}

// validatePropOp checks everything about prop_set, prop_rm and task that does
// not depend on file content.
func validatePropOp(op api.Op) error {
	if !vault.IsMarkdown(op.Path) {
		return badRequest("%s works on markdown notes only", op.Op)
	}
	switch op.Op {
	case api.OpPropSet:
		_, err := renderProp(op.Name, op.Value, nil)
		return err
	case api.OpPropRemove:
		return validatePropName(op.Name)
	case api.OpTask:
		if op.Line < 1 {
			return badRequest("task needs a line number >= 1")
		}
		return validateTaskStatus(op.Status)
	}
	return nil
}

// ---- batch ops ----

func (b *batch) propOp(op api.Op, edit func([]byte) ([]byte, error)) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	if err := checkSHA(st, op.SHA256); err != nil {
		return err
	}
	st.touched = true
	out, err := edit(st.content)
	if err != nil {
		return err
	}
	st.content = out
	st.edited = true
	return nil
}

func (b *batch) opPropSet(op api.Op) error {
	return b.propOp(op, func(c []byte) ([]byte, error) { return setProperty(c, op.Name, op.Value) })
}

func (b *batch) opPropRemove(op api.Op) error {
	return b.propOp(op, func(c []byte) ([]byte, error) { return removeProperty(c, op.Name) })
}

func (b *batch) opTask(op api.Op) error {
	return b.propOp(op, func(c []byte) ([]byte, error) { return setTaskStatus(c, op.Line, op.Status) })
}
