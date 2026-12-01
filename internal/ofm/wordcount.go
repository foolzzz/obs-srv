package ofm

import (
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// WordCount counts words and characters the way Obsidian's word count does.
// The frontmatter (through its closing fence line) is excluded. Characters is
// the length of the remaining text in UTF-16 code units. Every CJK ideograph,
// hiragana and katakana character is one word; other words are runs of
// letters and decimal digits. Inside a run, a straight apostrophe or hyphen
// joins two letters/digits, and a '.' or ',' joins two digits. Everything
// else separates words.
func WordCount(content []byte) (words, characters int) {
	var p Parsed
	parseFrontmatter(content, &p)
	body := content[p.BodyStart:]
	return countWords(body), utf16Len(body)
}

func utf16Len(b []byte) int {
	n := 0
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		if r >= 0x10000 {
			n += len(utf16.Encode([]rune{r}))
		} else {
			n++
		}
	}
	return n
}

// isCJKWord reports whether r counts as a word by itself.
func isCJKWord(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || (r >= 0x30A0 && r <= 0x30FF)
}

// isWordChar reports whether r can be part of a multi-character word.
func isWordChar(r rune) bool {
	return !isCJKWord(r) && (unicode.IsLetter(r) || unicode.Is(unicode.Nd, r) || unicode.IsMark(r))
}

func countWords(b []byte) int {
	rs := []rune(string(b))
	words := 0
	inWord := false
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case isCJKWord(r):
			words++
			inWord = false
		case isWordChar(r):
			if !inWord {
				words++
				inWord = true
			}
		case inWord && i+1 < len(rs) && joins(rs[i-1], r, rs[i+1]):
			// connector inside a word: keep the run going
		default:
			inWord = false
		}
	}
	return words
}

// joins reports whether connector c between prev and next stays inside a word.
func joins(prev, c, next rune) bool {
	switch c {
	case '\'', '-':
		return isWordChar(prev) && isWordChar(next)
	case '.', ',':
		return unicode.Is(unicode.Nd, prev) && unicode.Is(unicode.Nd, next)
	}
	return false
}
