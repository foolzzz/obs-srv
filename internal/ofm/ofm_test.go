package ofm

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitTarget(t *testing.T) {
	tests := []struct {
		name, in                string
		target, fragment, alias string
		escaped                 bool
	}{
		{"plain", "note", "note", "", "", false},
		{"alias", "note|label", "note", "", "label", false},
		{"fragment and alias", "dir/note#Head|label", "dir/note", "Head", "label", false},
		{"block fragment", "note#^tip-1", "note", "^tip-1", "", false},
		{"only fragment", "#Local heading", "", "Local heading", "", false},
		{"escaped pipe", `note\|label`, "note", "", "label", true},
		{"escaped pipe with fragment", `note#h\|label`, "note", "h", "label", true},
		{"trailing backslash dropped", `note\`, "note", "", "", false},
		{"spaces trimmed", "  note  #  Head  |  label  ", "note", "Head", "label", false},
		{"md extension kept", "dir/note.md", "dir/note.md", "", "", false},
		{"first hash splits", "a#b#c", "a", "b#c", "", false},
		{"alias keeps later pipes", "a|b|c", "a", "", "b|c", false},
		{"chinese", "记忆/画像#饮食|画像", "记忆/画像", "饮食", "画像", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, frag, alias, esc := SplitTarget(tt.in)
			if target != tt.target || frag != tt.fragment || alias != tt.alias || esc != tt.escaped {
				t.Errorf("SplitTarget(%q) = (%q,%q,%q,%v), want (%q,%q,%q,%v)",
					tt.in, target, frag, alias, esc, tt.target, tt.fragment, tt.alias, tt.escaped)
			}
		})
	}
}

func TestParseFrontmatter(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		wantFM    map[string]any
		wantErr   bool
		wantBody  string // text at BodyStart
		wantRaw   string
		wantAlias []string
	}{
		{"none", "# Title\n", nil, false, "# Title\n", "", nil},
		{"basic", "---\nkind: note\n---\nbody\n", map[string]any{"kind": "note"}, false, "body\n", "kind: note\n", nil},
		{"crlf", "---\r\nkind: note\r\n---\r\nbody\r\n", map[string]any{"kind": "note"}, false, "body\r\n", "kind: note\r\n", nil},
		{"empty block", "---\n---\nbody", map[string]any{}, false, "body", "", nil},
		{"unclosed is no frontmatter", "---\nkind: note\nbody\n", nil, false, "---\nkind: note\nbody\n", "", nil},
		{"fence must be exact", "--- \nkind: x\n---\n", nil, false, "--- \nkind: x\n---\n", "", nil},
		{"not at file start", "\n---\nkind: x\n---\n", nil, false, "\n---\nkind: x\n---\n", "", nil},
		{"invalid yaml keeps body offset", "---\nkind: [oops\n---\nbody", nil, true, "body", "kind: [oops\n", nil},
		{"non-map yaml is an error", "---\n- a\n- b\n---\nbody", nil, true, "body", "- a\n- b\n", nil},
		{"closing fence at eof", "---\na: 1\n---", map[string]any{"a": 1}, false, "", "a: 1\n", nil},
		{"aliases list", "---\naliases: [Dirt, ' 土壤 ', '']\n---\n", map[string]any{"aliases": []any{"Dirt", " 土壤 ", ""}}, false, "", "aliases: [Dirt, ' 土壤 ', '']\n", []string{"Dirt", "土壤"}},
		{"alias single", "---\nalias: Mulch\n---\n", map[string]any{"alias": "Mulch"}, false, "", "alias: Mulch\n", []string{"Mulch"}},
		{"aliases then alias", "---\naliases: [A]\nalias: B\n---\n", map[string]any{"aliases": []any{"A"}, "alias": "B"}, false, "", "aliases: [A]\nalias: B\n", []string{"A", "B"}},
		{"placeholder value is a mapping key", "---\na: {{x}}\nb: ok\n---\n", map[string]any{"a": map[string]any{"{ x }": nil}, "b": "ok"}, false, "", "a: {{x}}\nb: ok\n", nil},
		{"placeholder with colon", "---\ncreated: {{date:YYYY-MM-DD}}\nstatus: active\n---\n", map[string]any{"created": map[string]any{"{ date:YYYY-MM-DD }": nil}, "status": "active"}, false, "", "created: {{date:YYYY-MM-DD}}\nstatus: active\n", nil},
		{"null key becomes empty string", "---\n: novalue\nb: ok\n---\n", map[string]any{"": "novalue", "b": "ok"}, false, "", ": novalue\nb: ok\n", nil},
		{"mapping key with value", "---\n? {a: 1, b}\n: v\n---\n", map[string]any{"{ a: 1, b }": "v"}, false, "", "? {a: 1, b}\n: v\n", nil},
		{"sequence key", "---\n? [x, y]\n: v\n---\n", map[string]any{"[ x, y ]": "v"}, false, "", "? [x, y]\n: v\n", nil},
		{"placeholder keeps aliases", "---\nd: {{x}}\naliases: [A]\n---\n", map[string]any{"d": map[string]any{"{ x }": nil}, "aliases": []any{"A"}}, false, "", "d: {{x}}\naliases: [A]\n", []string{"A"}},
		{"unclosed flow is an error", "---\na: [unclosed\nb: ok\n---\n", nil, true, "", "a: [unclosed\nb: ok\n", nil},
		{"bad indent is an error", "---\na: ok\n  bad indent: x\nb: 2\n---\n", nil, true, "", "a: ok\n  bad indent: x\nb: 2\n", nil},
		{"duplicate key is an error", "---\na: 1\na: 2\n---\n", nil, true, "", "a: 1\na: 2\n", nil},
		{"unterminated string is an error", "---\nt: \"unterminated\nb: ok\n---\n", nil, true, "", "t: \"unterminated\nb: ok\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Parse([]byte(tt.in))
			if !reflect.DeepEqual(p.Frontmatter, tt.wantFM) {
				t.Errorf("Frontmatter = %#v, want %#v", p.Frontmatter, tt.wantFM)
			}
			if (p.FrontmatterErr != "") != tt.wantErr {
				t.Errorf("FrontmatterErr = %q, wantErr %v", p.FrontmatterErr, tt.wantErr)
			}
			if got := tt.in[p.BodyStart:]; got != tt.wantBody {
				t.Errorf("body = %q, want %q", got, tt.wantBody)
			}
			if p.FrontmatterRaw != tt.wantRaw {
				t.Errorf("FrontmatterRaw = %q, want %q", p.FrontmatterRaw, tt.wantRaw)
			}
			if !reflect.DeepEqual(p.Aliases, tt.wantAlias) {
				t.Errorf("Aliases = %#v, want %#v", p.Aliases, tt.wantAlias)
			}
		})
	}
}

func TestParseTags(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"frontmatter list", "---\ntags: [garden, '#soil']\n---\n", []string{"garden", "soil"}},
		{"frontmatter string split", "---\ntags: \"a, b  #c\"\n---\n", []string{"a", "b", "c"}},
		{"frontmatter tag key", "---\ntag: solo\n---\n", []string{"solo"}},
		{"inline basic", "text #todo here\n", []string{"todo"}},
		{"inline at line start", "#start of line\n", []string{"start"}},
		{"nested", "see #tag/nested and #a/b/c\n", []string{"tag/nested", "a/b/c"}},
		{"numeric only is not a tag", "item #123 and #2024-01\n", []string{"2024-01"}},
		{"digits with letter is a tag", "#1st place\n", []string{"1st"}},
		{"heading marker is not a tag", "# Title\n## Sub\n", nil},
		{"not after word char", "a#b and C#\n", nil},
		{"unicode", "喜欢 #中文标签 和 #偏好/饮食。\n", []string{"中文标签", "偏好/饮食。"}},
		{"cjk and fullwidth punctuation stay in tag", "PR #3017796）合入，在三区发布 x\n", []string{"3017796）合入，在三区发布"}},
		{"cjk enumeration comma stays", "#d4d4d4、Monaco 12\n", []string{"d4d4d4、Monaco"}},
		{"en dash ends tag and later hash is not after space", "#1e1e1e–#2b2b2b\n", []string{"1e1e1e"}},
		{"general punctuation ends tag", "#alpha…beta #gamma”delta\n", []string{"alpha", "gamma"}},
		{"slash inside numeric-leading tag", "#130/131 done\n", []string{"130/131"}},
		{"trailing ascii punctuation ends tag", "#tag. #other, #third;\n", []string{"tag", "other", "third"}},
		{"parenthesised hash is not after whitespace", "(#tag)\n", nil},
		{"digits only", "#1984\n", nil},
		{"underscore and dash", "#snake_case #kebab-case\n", []string{"snake_case", "kebab-case"}},
		{"fenced code ignored", "```\n#nottag\n```\n#real\n", []string{"real"}},
		{"tilde fence ignored", "~~~\n#nottag\n~~~\n", nil},
		{"indented code ignored", "para\n\n    #nottag\n\n#real\n", []string{"real"}},
		{"inline code ignored", "`#nottag` and #real\n", []string{"real"}},
		{"url fragment ignored", "see https://example.com/page #real and https://example.com/#frag\n", []string{"real"}},
		{"spaced link destination is plain text", "[a #x](http://e.com/ #y) #real\n", []string{"x", "y", "real"}},
		{"wikilink content ignored", "[[note #h]] #real\n", []string{"real"}},
		{"dedupe case-insensitive first wins", "---\ntags: [Garden]\n---\n#garden #GARDEN #other\n", []string{"Garden", "other"}},
		{"frontmatter first then inline order", "---\ntags: [b]\n---\n#a #c\n", []string{"b", "a", "c"}},
		{"not parsed inside frontmatter body", "---\nnote: '#nottag'\n---\n", nil},
		{"crlf", "---\r\ntags: [x]\r\n---\r\n#y and #z\r\n", []string{"x", "y", "z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse([]byte(tt.in)).Tags
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Tags = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestInlineTagStart covers where a '#' may begin a tag (the table was
// produced by running each input through Obsidian's own metadata parser).
func TestInlineTagStart(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"a #t0 x", []string{"t0"}},
		{"**#t8** x", []string{"t8"}},
		{"[#t15]", []string{"t15"}},
		{"#t20/#t21", []string{"t20/", "t21"}},
		{"*#a*", []string{"a"}},
		{"_#b_", []string{"b"}},
		{"__#c__", []string{"c"}},
		{"~~#d~~", []string{"d"}},
		{"==#e==", []string{"e"}},
		{"[#f](http://x.y)", []string{"f"}},
		{"x [#h] y", []string{"h"}},
		{"x[#i]", []string{"i"}},
		{"> #k", []string{"k"}},
		{"- #l", []string{"l"}},
		{"1. #m", []string{"m"}},
		{"## #n x", []string{"n"}},
		{"| #o | x |\n|---|---|\n| #o2 | y |", []string{"o", "o2"}},
		{"|#p|q|\n|-|-|\n|#p2|r|", []string{"p", "p2"}},
		{"%%#q%%", []string{"q"}},
		{"<b>#r</b>", []string{"r"}},
		{"x **#s**", []string{"s"}},
		{"a**#t**b", []string{"t"}},
		{"x*#u*", []string{"u"}},
		{"#v#w", []string{"v", "w"}},
		{"#x1 #x2", []string{"x1", "x2"}},
		{"(#t1)", nil},
		{"、#t2", nil},
		{"–#t3", nil},
		{"/#t4", nil},
		{"*#t5 x", nil},
		{"w#t6", nil},
		{"（#t7）", nil},
		{"_#t9", nil},
		{"-#t10", nil},
		{"1#t11", nil},
		{"中#t12", nil},
		{"。#t13", nil},
		{"\"#t14", nil},
		{"=#t16", nil},
		{":#t17", nil},
		{",#t18", nil},
		{"!#t19", nil},
		{"x—#t22", nil},
		{"x…#t23", nil},
		{"x“#t24", nil},
		{"x.#t25", nil},
		{"x)#t26", nil},
		{"x~#t27", nil},
		{"x+#t28", nil},
		{"x`#t29`", nil},
		{"x\\#t30", nil},
		{"x%#t31", nil},
		{"x&#t32", nil},
		{"x;#t33", nil},
		{"x?#t34", nil},
		{"x@#t35", nil},
		{"x^#t36", nil},
		{"x{#t37", nil},
		{"x|#t38", nil},
		{"x}#t39", nil},
		{"x<#t40", nil},
		{"x>#t41", nil},
		{"x$#t42", nil},
		{"x'#t43", nil},
		{"`#j`", nil},
		{"x#y z", nil},
		{"\\#z1", nil},
		{"(#z2 x", nil},
		{"[x](#z3)", nil},
		{"![[#z4]]", nil},
		{"x [[note|#z5]]", nil},
		{"***#a1***", []string{"a1"}},
		{"a_#b1_c", nil},
		{"_#b2_x", nil},
		{"#1#a3", nil},
		{"[a #x4](http://e.com/ #y4) #real4", []string{"x4", "y4", "real4"}},
		{"x **#s5**y", []string{"s5"}},
		{"**#s6", nil},
		{"~~#d7", nil},
		{"%%#q8", []string{"q8"}},
		{"[#i9", nil},
		{"x ==#e10== y", []string{"e10"}},
		{"#t11_", []string{"t11_"}},
		{"_#t12__", nil},
		{"__#t13_", []string{"t13"}},
		{"x _#t14_ y", []string{"t14"}},
		{"**a #t15**", []string{"t15"}},
		{"* #t16", []string{"t16"}},
		{"*#t17**", nil},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got := Parse([]byte(tt.in)).Tags
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Tags = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseHeadings(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Heading
	}{
		{"atx levels", "# One\n## Two\n###### Six\n", []Heading{{1, "One", 1}, {2, "Two", 2}, {6, "Six", 3}}},
		{"closing hashes removed", "## Title ##\n", []Heading{{2, "Title", 1}}},
		{"setext", "Title\n=====\n\nSub\n---\n", []Heading{{1, "Title", 1}, {2, "Sub", 4}}},
		{"seven hashes is not a heading", "####### no\n", nil},
		{"no space is not a heading", "#no\n", nil},
		{"fenced code ignored", "```\n# not\n```\n# yes\n", []Heading{{1, "yes", 4}}},
		{"indented code ignored", "para\n\n    # not\n\n# yes\n", []Heading{{1, "yes", 5}}},
		{"line counts frontmatter", "---\na: 1\n---\n# H\n", []Heading{{1, "H", 4}}},
		{"chinese", "# 记忆索引\n", []Heading{{1, "记忆索引", 1}}},
		{"crlf", "# One\r\n\r\n## Two\r\n", []Heading{{1, "One", 1}, {2, "Two", 3}}},
		{"heading in list item", "- item\n\n  ## inner\n", []Heading{{2, "inner", 3}}},
		{"trailing spaces trimmed", "#   Spaced   \n", []Heading{{1, "Spaced", 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse([]byte(tt.in)).Headings
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Headings = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseBlocks(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Block
	}{
		{"paragraph", "Water deeply. ^tip-1\n", []Block{{"tip-1", 1}}},
		{"list item", "- a\n- b ^item-2\n", []Block{{"item-2", 2}}},
		{"own line", "^solo\n", []Block{{"solo", 1}}},
		{"needs whitespace before", "a^b\n", nil},
		{"must be at end", "text ^id more\n", nil},
		{"trailing spaces ok", "text ^id  \n", []Block{{"id", 1}}},
		{"bad chars", "text ^bad_id\n", nil},
		{"crlf", "text ^id\r\nnext ^id2\r\n", []Block{{"id", 1}, {"id2", 2}}},
		{"fenced code ignored", "```\ncode ^nope\n```\ntext ^yes\n", []Block{{"yes", 4}}},
		{"inline code ignored", "`x ^nope`\n", nil},
		{"line counts frontmatter", "---\na: 1\n---\ntext ^id\n", []Block{{"id", 4}}},
		{"in frontmatter ignored", "---\na: x ^no\n---\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse([]byte(tt.in)).Blocks
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Blocks = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseLinks(t *testing.T) {
	type want struct {
		raw, target, frag, alias string
		embed, esc               bool
		line                     int
	}
	tests := []struct {
		name string
		in   string
		want []want
	}{
		{"basic", "see [[note]] now", []want{{raw: "[[note]]", target: "note", line: 1}}},
		{"path alias fragment", "[[dir/note#Head|label]]", []want{{raw: "[[dir/note#Head|label]]", target: "dir/note", frag: "Head", alias: "label", line: 1}}},
		{"block ref", "[[a#^tip-1]]", []want{{raw: "[[a#^tip-1]]", target: "a", frag: "^tip-1", line: 1}}},
		{"empty target heading", "[[#Local heading]]", []want{{raw: "[[#Local heading]]", frag: "Local heading", line: 1}}},
		{"embed", "![[img/leaf.png]]", []want{{raw: "![[img/leaf.png]]", target: "img/leaf.png", embed: true, line: 1}}},
		{"embed note with block", "![[a#^b]]", []want{{raw: "![[a#^b]]", target: "a", frag: "^b", embed: true, line: 1}}},
		{"md extension kept", "[[dir/note.md]]", []want{{raw: "[[dir/note.md]]", target: "dir/note.md", line: 1}}},
		{"chinese", "详见[[记忆/画像#饮食|画像]]。", []want{{raw: "[[记忆/画像#饮食|画像]]", target: "记忆/画像", frag: "饮食", alias: "画像", line: 1}}},
		{"table escaped pipe", "| a | b |\n| - | - |\n| 1 | [[x\\|label]] |\n", []want{{raw: `[[x\|label]]`, target: "x", alias: "label", esc: true, line: 3}}},
		{"two on a line", "[[a]] and [[b]]", []want{{raw: "[[a]]", target: "a", line: 1}, {raw: "[[b]]", target: "b", line: 1}}},
		{"unclosed ignored", "[[broken link\nnext [[ok]]", []want{{raw: "[[ok]]", target: "ok", line: 2}}},
		{"nested open bracket", "[[a [[b]]", []want{{raw: "[[b]]", target: "b", line: 1}}},
		{"blank inner ignored", "[[ ]] [[]]", nil},
		{"fenced code ignored", "```\n[[no]]\n```\n[[yes]]", []want{{raw: "[[yes]]", target: "yes", line: 4}}},
		{"tilde fence ignored", "~~~\n[[no]]\n~~~\n", nil},
		{"indented code ignored", "para\n\n    [[no]]\n\n[[yes]]", []want{{raw: "[[yes]]", target: "yes", line: 5}}},
		{"inline code ignored", "`[[no]]` and [[yes]]", []want{{raw: "[[yes]]", target: "yes", line: 1}}},
		{"double backtick span", "``[[no]] `x` ``[[yes]]", []want{{raw: "[[yes]]", target: "yes", line: 1}}},
		{"link right after span", "`x`[[yes]]`y`", []want{{raw: "[[yes]]", target: "yes", line: 1}}},
		{"link right before span", "[[yes]]`[[no]]`", []want{{raw: "[[yes]]", target: "yes", line: 1}}},
		{"code span in table cell", "| a |\n| - |\n| `[[no]]` [[yes]] |\n", []want{{raw: "[[yes]]", target: "yes", line: 3}}},
		{"frontmatter links ignored", "---\nrel: '[[no]]'\n---\n[[yes]]", []want{{raw: "[[yes]]", target: "yes", line: 4}}},
		{"fence after link", "[[a]]\n```\n[[no]]\n```\n[[b]]", []want{{raw: "[[a]]", target: "a", line: 1}, {raw: "[[b]]", target: "b", line: 5}}},
		{"crlf", "---\r\na: 1\r\n---\r\n[[a]]\r\n\r\n[[b|x]]\r\n", []want{{raw: "[[a]]", target: "a", line: 4}, {raw: "[[b|x]]", target: "b", alias: "x", line: 6}}},
		{"link in blockquote", "> quote [[a]]", []want{{raw: "[[a]]", target: "a", line: 1}}},
		{"link in list", "- [[a]]\n  - [[b]]", []want{{raw: "[[a]]", target: "a", line: 1}, {raw: "[[b]]", target: "b", line: 2}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Parse([]byte(tt.in))
			var got []want
			for _, l := range p.Links {
				if tt.in[l.Start:l.End] != l.Raw {
					t.Errorf("Raw %q != content[%d:%d] %q", l.Raw, l.Start, l.End, tt.in[l.Start:l.End])
				}
				got = append(got, want{l.Raw, l.Target, l.Fragment, l.Alias, l.Embed, l.EscapedPipe, l.Line})
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("links = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseNeverPanicsOnOddInput(t *testing.T) {
	inputs := []string{"", "---", "---\n", "---\n---", "[[", "]]", "![[", "`", "```", "#", "^", "\r", "\r\n---\r\n",
		strings.Repeat("[[", 50), "# \n", "```\n", "    \n", "`[[a`"}
	for _, in := range inputs {
		p := Parse([]byte(in))
		if p.BodyStart > len(in) {
			t.Errorf("Parse(%q): BodyStart %d beyond input", in, p.BodyStart)
		}
	}
}

func TestAliasesKeepOnlyStrings(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"numbers and booleans dropped", "---\naliases: [1063001, real alias, true, 2.5]\n---\n", []string{"real alias"}},
		{"numeric scalar dropped", "---\naliases: 123\n---\n", nil},
		{"string scalar kept", "---\naliases: one\n---\n", []string{"one"}},
		{"alias key too", "---\nalias: [x, 7]\n---\n", []string{"x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Parse([]byte(c.in)).Aliases
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Errorf("Aliases = %q, want %q", got, c.want)
			}
		})
	}
}
