package osearch

import (
	"fmt"
	"regexp"
	"strings"
)

// jsRegex holds a JavaScript regex body compiled to RE2 in both
// case-insensitive and case-sensitive form.
type jsRegex struct {
	ci, cs *regexp.Regexp
}

func (r *jsRegex) match(s string, matchCase bool) bool {
	if matchCase {
		return r.cs.MatchString(s)
	}
	return r.ci.MatchString(s)
}

// compileJSRegex translates a JavaScript regex body to RE2 and compiles it.
// Constructs RE2 cannot express (lookaround, backreferences) are rejected.
// The error text is relative to the body; offset is the body's first rune
// position in the query so positions can be reported.
func compileJSRegex(body string, offset int) (*jsRegex, error) {
	src, off, err := translateJSRegex(body)
	if err != nil {
		return nil, &SyntaxError{Pos: offset + off + 1, Msg: err.Error()}
	}
	ci, err := regexp.Compile("(?i)" + src)
	if err != nil {
		return nil, &SyntaxError{Pos: offset + 1, Msg: "invalid regular expression: " + err.Error()}
	}
	cs, err := regexp.Compile(src)
	if err != nil {
		return nil, &SyntaxError{Pos: offset + 1, Msg: "invalid regular expression: " + err.Error()}
	}
	return &jsRegex{ci: ci, cs: cs}, nil
}

// translateJSRegex rewrites the JavaScript-only syntax RE2 spells
// differently. It returns the rune offset of the offending construct on error.
func translateJSRegex(body string) (string, int, error) {
	rs := []rune(body)
	var b strings.Builder
	inClass := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\':
			if i+1 >= len(rs) {
				return "", i, fmt.Errorf("regular expression ends with a backslash")
			}
			n := rs[i+1]
			switch {
			case n >= '1' && n <= '9' && !inClass:
				return "", i, fmt.Errorf("backreferences are not supported in regular expressions")
			case n == 'k':
				return "", i, fmt.Errorf("named backreferences are not supported in regular expressions")
			case n == 'c':
				return "", i, fmt.Errorf("control-character escapes are not supported in regular expressions")
			case n == '0':
				b.WriteString(`\x00`)
				i++
			case n == '/':
				b.WriteByte('/')
				i++
			case n == 'u':
				hex, used, ok := jsUnicodeEscape(rs[i+2:])
				if !ok {
					return "", i, fmt.Errorf("invalid \\u escape in regular expression")
				}
				fmt.Fprintf(&b, `\x{%s}`, hex)
				i += used
			default:
				b.WriteRune(c)
				b.WriteRune(n)
				i++
			}
		case inClass:
			switch c {
			case ']':
				inClass = false
				b.WriteRune(c)
			case '[':
				b.WriteString(`\[`) // RE2 would read "[:" as a POSIX class
			default:
				b.WriteRune(c)
			}
		case c == '[':
			// JavaScript: "[]" matches nothing and "[^]" matches anything.
			if i+1 < len(rs) && rs[i+1] == ']' {
				b.WriteString(`[^\s\S]`)
				i++
			} else if i+2 < len(rs) && rs[i+1] == '^' && rs[i+2] == ']' {
				b.WriteString(`[\s\S]`)
				i += 2
			} else {
				inClass = true
				b.WriteRune(c)
				if i+1 < len(rs) && rs[i+1] == '^' {
					b.WriteRune('^')
					i++
				}
			}
		case c == '(' && i+1 < len(rs) && rs[i+1] == '?':
			rest := string(rs[i+2:])
			switch {
			case strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "!"):
				return "", i, fmt.Errorf("lookahead is not supported in regular expressions")
			case strings.HasPrefix(rest, "<=") || strings.HasPrefix(rest, "<!"):
				return "", i, fmt.Errorf("lookbehind is not supported in regular expressions")
			case strings.HasPrefix(rest, "<"):
				b.WriteString("(?P<")
				i += 2
			default:
				b.WriteRune(c)
			}
		default:
			b.WriteRune(c)
		}
	}
	return b.String(), 0, nil
}

// jsUnicodeEscape parses the part after "\u": XXXX or {X...}. It returns the
// hex digits and how many runes after the 'u' were consumed, counting 'u'.
func jsUnicodeEscape(rs []rune) (string, int, bool) {
	isHex := func(r rune) bool {
		return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
	}
	if len(rs) > 0 && rs[0] == '{' {
		end := 1
		for end < len(rs) && isHex(rs[end]) {
			end++
		}
		if end == 1 || end >= len(rs) || rs[end] != '}' {
			return "", 0, false
		}
		return string(rs[1:end]), end + 2, true
	}
	if len(rs) < 4 {
		return "", 0, false
	}
	for _, r := range rs[:4] {
		if !isHex(r) {
			return "", 0, false
		}
	}
	return string(rs[:4]), 5, true
}
