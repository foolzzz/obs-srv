package ofm

import "testing"

func TestWordCount(t *testing.T) {
	tests := []struct {
		name         string
		content      string
		words, chars int
	}{
		{"plain english", "hello world", 2, 11},
		{"cjk one word per character", "你好世界", 4, 4},
		{"mixed latin and cjk", "hello 你好 world", 4, 14},
		{"apostrophe and hyphen join", "don't stop-me now", 3, 17},
		{"markdown heading and bold", "# Title\n\nSome **bold** text", 4, 27},
		{"wikilink and markdown link", "[[link|alias]] and [x](http://a.b)", 7, 34},
		{"frontmatter excluded", "---\nk: v\n---\nbody words here", 3, 15},
		{"code fence content counts", "```\ncode block words\n```\nafter", 4, 30},
		{"decimal and thousands separators", "1.5 and 2,000 and 3", 5, 19},
		{"emoji counts two code units", "emoji 😀 test", 2, 13},
		{"japanese kana and kanji", "日本語テキスト", 7, 7},
		{"korean words", "한국어 텍스트", 2, 7},
		{"underscore separates", "snake_case word", 3, 15},
		{"dot between letters separates", "a.b.c end.", 4, 10},
		{"curly apostrophe separates", "U.S.A. it’s", 5, 11},
		{"accented letters", "über café naïve", 3, 15},
		{"tag and highlight markers", "#tag ==hl== x", 3, 13},
		{"slash percent dollar", "a/b 100% $5", 4, 11},
		{"newline separates", "line1\nline2", 2, 11},
		{"em dash separates", "word—word", 2, 9},
		{"plus and hash", "C++ and C#", 3, 10},
		{"underscore then hyphen", "x_y-z", 2, 5},
		{"extra spaces", "  spaced   out  ", 2, 16},
		{"symbols are not words", "Ⅳ ① ²", 0, 5},
		{"empty", "", 0, 0},
		{"crlf frontmatter excluded", "---\r\nk: v\r\n---\r\nbody words", 2, 10},
		{"unterminated frontmatter counts, fence line is a word", "---\nk: v\nbody", 4, 13},
		{"trailing hyphen does not join", "well- done", 2, 10},
		{"decomposed accent stays in word", "café ok", 2, 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, c := WordCount([]byte(tt.content))
			if w != tt.words || c != tt.chars {
				t.Errorf("WordCount(%q) = %d words, %d chars; want %d, %d", tt.content, w, c, tt.words, tt.chars)
			}
		})
	}
}
