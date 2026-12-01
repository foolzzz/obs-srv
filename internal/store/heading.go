package store

import (
	"strings"
)

type atxHeading struct {
	level     int
	text      string
	lineStart int // offset of the heading line
	lineEnd   int // offset just after the line's newline (or len(content))
}

// scanHeadings returns the ATX headings of a markdown file in order, skipping
// YAML frontmatter and fenced code blocks.
func scanHeadings(content string) []atxHeading {
	var out []atxHeading
	pos := skipFrontmatter(content)
	var fenceCh byte
	fenceLen := 0
	for pos < len(content) {
		end := strings.IndexByte(content[pos:], '\n')
		next := len(content)
		line := content[pos:]
		if end >= 0 {
			next = pos + end + 1
			line = content[pos : pos+end]
		}
		line = strings.TrimSuffix(line, "\r")

		if ch, n, rest, ok := fenceOpen(line); ok {
			switch {
			case fenceLen == 0:
				fenceCh, fenceLen = ch, n
			case ch == fenceCh && n >= fenceLen && strings.TrimSpace(rest) == "":
				fenceLen = 0
			}
		} else if fenceLen == 0 {
			if lvl, text, ok := parseATX(line); ok {
				out = append(out, atxHeading{level: lvl, text: text, lineStart: pos, lineEnd: next})
			}
		}
		pos = next
	}
	return out
}

// skipFrontmatter returns the offset just after a leading YAML block, or 0.
func skipFrontmatter(content string) int {
	if !strings.HasPrefix(content, "---\n") && !strings.HasPrefix(content, "---\r\n") {
		return 0
	}
	pos := strings.IndexByte(content, '\n') + 1
	for pos < len(content) {
		end := strings.IndexByte(content[pos:], '\n')
		next := len(content)
		line := content[pos:]
		if end >= 0 {
			next = pos + end + 1
			line = content[pos : pos+end]
		}
		line = strings.TrimRight(line, " \t\r")
		if line == "---" || line == "..." {
			return next
		}
		pos = next
	}
	return 0 // unterminated: treat as no frontmatter
}

// fenceOpen recognises a code fence line (three or more ` or ~, indented at
// most three spaces). It returns the fence character, run length and the rest
// of the line.
func fenceOpen(line string) (ch byte, n int, rest string, ok bool) {
	i := 0
	for i < len(line) && i < 4 && line[i] == ' ' {
		i++
	}
	if i > 3 || i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, "", false
	}
	ch = line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < 3 {
		return 0, 0, "", false
	}
	return ch, j - i, line[j:], true
}

// parseATX parses "## Title ##" into level and text.
func parseATX(line string) (level int, text string, ok bool) {
	i := 0
	for i < len(line) && i < 4 && line[i] == ' ' {
		i++
	}
	if i > 3 {
		return 0, "", false
	}
	j := i
	for j < len(line) && line[j] == '#' {
		j++
	}
	level = j - i
	if level < 1 || level > 6 {
		return 0, "", false
	}
	if j < len(line) && line[j] != ' ' && line[j] != '\t' {
		return 0, "", false
	}
	text = strings.TrimSpace(line[j:])
	// Optional closing sequence of #s, separated by whitespace.
	if t := strings.TrimRight(text, "#"); t != text && (t == "" || t[len(t)-1] == ' ' || t[len(t)-1] == '\t') {
		text = strings.TrimSpace(t)
	}
	return level, text, true
}

// appendUnderHeading inserts text at the end of the section of the first
// heading whose text equals heading (case-insensitive). The text goes after
// the section's last non-blank line; blank lines that followed it are kept.
func appendUnderHeading(content, heading, text string) (string, bool) {
	hs := scanHeadings(content)
	want := strings.TrimSpace(heading)
	idx := -1
	for i, h := range hs {
		if strings.EqualFold(h.text, want) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", false
	}
	h := hs[idx]
	sectionEnd := len(content)
	for _, n := range hs[idx+1:] {
		if n.level <= h.level {
			sectionEnd = n.lineStart
			break
		}
	}
	// pos: just after the last non-blank line in the section (heading included).
	pos := h.lineEnd
	for p := h.lineEnd; p < sectionEnd; {
		end := strings.IndexByte(content[p:sectionEnd], '\n')
		next := sectionEnd
		line := content[p:sectionEnd]
		if end >= 0 {
			next = p + end + 1
			line = content[p : p+end]
		}
		if strings.TrimSpace(line) != "" {
			pos = next
		}
		p = next
	}
	prefix := ""
	if pos > 0 && content[pos-1] != '\n' {
		prefix = "\n"
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return content[:pos] + prefix + text + content[pos:], true
}

// prependText inserts text at the start of the body (right after the
// frontmatter), or right after the first heading whose text equals heading
// (case-insensitive). The inserted text always ends with a newline, and its
// line endings follow the file (CRLF stays CRLF).
func prependText(content, heading, text string) (string, bool) {
	eol := "\n"
	if i := strings.IndexByte(content, '\n'); i > 0 && content[i-1] == '\r' {
		eol = "\r\n"
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if eol == "\r\n" {
		text = strings.ReplaceAll(text, "\n", eol)
	}
	pos := skipFrontmatter(content)
	prefix := ""
	if strings.TrimSpace(heading) != "" {
		want := strings.TrimSpace(heading)
		found := false
		for _, h := range scanHeadings(content) {
			if strings.EqualFold(h.text, want) {
				pos, found = h.lineEnd, true
				break
			}
		}
		if !found {
			return "", false
		}
		if pos > 0 && content[pos-1] != '\n' {
			prefix = eol
		}
	} else if pos > 0 && content[pos-1] != '\n' {
		prefix = eol
	}
	return content[:pos] + prefix + text + content[pos:], true
}
