package osearch

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/ofm"
)

// probeNotes is the fixture vault the query expectations are written for.
var probeNotes = map[string]string{
	"probe4/zebra-name.md": "nothing relevant here",
	"probe4/body-only.md":  "the zebra is in the body\nsecond line has Apple",
	"probe4/tagged.md":     "---\ntags: [fruit/apple]\nstatus: done\nprice: 5\n---\n# Intro\nplain words\n## Tasks\n- [ ] buy milk\n- [x] buy bread\n\npara one line\npara one line two red\n\nother para blue",
	"probe4/case.md":       "Red apple and GREEN pear",
	"probe4/inline.md":     "text #fruit inline\nred and blue on one line",
}

func docFor(path, content string) *Doc {
	p := ofm.Parse([]byte(content))
	d := &Doc{Path: path, Content: content, Frontmatter: p.Frontmatter, Tags: p.Tags}
	for _, h := range p.Headings {
		d.HeadingLines = append(d.HeadingLines, h.Line)
	}
	for _, t := range p.Tasks {
		d.Tasks = append(d.Tasks, Task{Status: t.Status, Text: t.Text})
	}
	return d
}

func matchNames(t *testing.T, query string, notes map[string]string) []string {
	t.Helper()
	q, err := Parse(query)
	if err != nil {
		t.Fatalf("Parse(%q): %v", query, err)
	}
	var out []string
	for p, c := range notes {
		if q.Match(docFor(p, c)) {
			out = append(out, strings.TrimSuffix(p[strings.LastIndex(p, "/")+1:], ".md"))
		}
	}
	slices.Sort(out)
	return out
}

func TestMatchProbeVault(t *testing.T) {
	tests := []struct {
		query string
		want  []string
	}{
		{`zebra`, []string{"body-only", "zebra-name"}},
		{`file:zebra`, []string{"zebra-name"}},
		{`path:probe4`, []string{"body-only", "case", "inline", "tagged", "zebra-name"}},
		{`content:zebra`, []string{"body-only"}},
		{`"second line"`, []string{"body-only"}},
		{`zebra OR pear`, []string{"body-only", "case", "zebra-name"}},
		{`red -blue`, []string{"case"}},
		{`tag:#fruit`, []string{"inline", "tagged"}},
		{`tag:fruit`, []string{"inline", "tagged"}},
		{`tag:#fruit/apple`, []string{"tagged"}},
		{`tag:fruit/app`, nil},
		{`line:(red blue)`, []string{"inline"}},
		{`block:(red blue)`, []string{"inline"}},
		{`section:(milk bread)`, []string{"tagged"}},
		{`section:(milk plain)`, nil},
		{`task:milk`, []string{"tagged"}},
		{`task-todo:bread`, nil},
		{`task-todo:milk`, []string{"tagged"}},
		{`task-done:bread`, []string{"tagged"}},
		{`[status]`, []string{"tagged"}},
		{`[status:done]`, []string{"tagged"}},
		{`[price:5]`, []string{"tagged"}},
		{`[price:6]`, nil},
		{`[missing]`, nil},
		{`/gr[e]+n/`, []string{"case"}},
		{`match-case:Red`, []string{"case"}},
		{`match-case:red`, []string{"inline", "tagged"}},
		{`apple pear`, []string{"case"}},
		{`(red OR zebra) -pear`, []string{"body-only", "inline", "tagged", "zebra-name"}},
		{`-zebra`, []string{"case", "inline", "tagged"}},
		{`ignore-case:RED`, []string{"case", "inline", "tagged"}},
		{`file:(zebra OR case)`, []string{"case", "zebra-name"}},
		{`[status:(done OR open)]`, []string{"tagged"}},
		{`[status:"don"]`, []string{"tagged"}},
		{`block:(para blue)`, []string{"tagged"}},
		{`block:(one blue)`, []string{"inline"}},
		{`block:(milk bread)`, nil},
		{`block:(one red)`, []string{"inline", "tagged"}},
		{`line:("one line" red)`, []string{"inline", "tagged"}},
		{`line:("one line" two)`, []string{"tagged"}},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			got := matchNames(t, tc.query, probeNotes)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

func TestMatchPropertyValues(t *testing.T) {
	notes := map[string]string{
		"a.md": "---\naliases: [Alpha, Beta]\nrank: 3\nflag: true\nnested:\n  k: v\n---\nbody",
		"b.md": "---\nname: gamma\n---\nbody",
	}
	tests := []struct {
		query string
		want  []string
	}{
		{`[aliases:beta]`, []string{"a"}},
		{`[aliases:gamma]`, nil},
		{`[rank:3]`, []string{"a"}},
		{`[flag:true]`, []string{"a"}},
		{`[NAME:gamma]`, []string{"b"}},
		{`[name:/^gam/]`, []string{"b"}},
		{`[name:match-case:Gamma]`, nil},
		{`-[name]`, []string{"a"}},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			if got := matchNames(t, tc.query, notes); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name  string
		query string
		pos   int
		msg   string
	}{
		{"unclosed paren", `(a b`, 1, "never closed"},
		{"stray close paren", `a b)`, 4, "unbalanced"},
		{"unterminated quote", `x "abc`, 3, "unterminated quote"},
		{"empty phrase", `""`, 1, "empty phrase"},
		{"unterminated regex", `a /abc`, 3, "unterminated regular"},
		{"empty regex", `//`, 1, "empty regular"},
		{"empty operator", `file:`, 1, "needs a term"},
		{"operator before space", `path: x`, 1, "needs a term"},
		{"operator before paren", `(tag:)`, 2, "needs a term"},
		{"lonely negation", `a -`, 3, "negate"},
		{"leading OR", `OR a`, 1, "expected a search term"},
		{"trailing OR", `a OR`, 5, "expected a search term"},
		{"double OR", `a OR OR b`, 6, "expected a search term"},
		{"empty group", `()`, 2, "expected a search term"},
		{"unterminated property", `a [status`, 3, "missing ']'"},
		{"empty property", `[]`, 1, "empty property name"},
		{"empty property value", `[status:]`, 1, "empty property value"},
		{"lookahead", `/a(?=b)/`, 3, "lookahead"},
		{"lookbehind", `/(?<!a)b/`, 2, "lookbehind"},
		{"backreference", `/(a)\1/`, 5, "backreferences"},
		{"bad regex", `/a(/`, 2, "invalid regular expression"},
		{"junk after regex", `/a/b`, 4, "unexpected"},
		{"tag with regex", `tag:/a/`, 1, "plain tag"},
		{"error inside property value", `[p:(a]`, 4, "never closed"},
		{"too deep", strings.Repeat("(", 40) + "a" + strings.Repeat(")", 40), 33, "nested too deeply"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.query)
			var se *SyntaxError
			if !errors.As(err, &se) {
				t.Fatalf("Parse(%q) error = %v, want *SyntaxError", tc.query, err)
			}
			if se.Pos != tc.pos || !strings.Contains(se.Msg, tc.msg) {
				t.Errorf("Parse(%q) = {pos %d, %q}, want pos %d containing %q", tc.query, se.Pos, se.Msg, tc.pos, tc.msg)
			}
		})
	}
}

func TestParseAcceptsTrickyWords(t *testing.T) {
	for _, q := range []string{`a-b`, `https://example.com/x`, `ORANGE`, `and`, `file`, `"a)b"`, `x/y/z`, `tag:"a b"`, `C++`} {
		if _, err := Parse(q); err != nil {
			t.Errorf("Parse(%q): %v", q, err)
		}
	}
}

func TestRegexTranslation(t *testing.T) {
	tests := []struct {
		name  string
		query string
		text  string
		want  bool
	}{
		{"case insensitive by default", `/GREEN/`, "green", true},
		{"match-case regex", `match-case:/GREEN/`, "green", false},
		{"escaped slash", `/a\/b/`, "a/b", true},
		{"slash in class", `/[/]x/`, "/x", true},
		{"named group", `/(?<w>ab)+/`, "abab", true},
		{"unicode escape", `/ét/`, "été", true},
		{"unicode braces", `/\u{e9}t/`, "été", true},
		{"empty negated class", `/a[^]c/`, "abc", true},
		{"literal bracket in class", `/[[]x/`, "[x", true},
		{"anchors", `/^red$/`, "red", true},
		{"anchors dont span lines", `/^red$/`, "red\nblue", false},
		{"alternation", `/cat|dog/`, "hotdog", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q, err := Parse(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			if got := q.Match(docFor("n.md", tc.text)); got != tc.want {
				t.Errorf("%s on %q = %v, want %v", tc.query, tc.text, got, tc.want)
			}
		})
	}
}

func TestSnippet(t *testing.T) {
	tests := []struct {
		name, query, content, want string
	}{
		{"first matching line trimmed", `apple`, "intro\n   has Apple pie  \napple again", "has Apple pie"},
		{"negated terms are ignored", `-intro apple`, "intro apple\nplain", "intro apple"},
		{"regex", `/p[a-z]+e/`, "x\nthe pie\n", "the pie"},
		{"match-case respected", `match-case:Red`, "red\nRed one", "Red one"},
		{"no text term", `[status]`, "---\nstatus: x\n---\n", ""},
		{"file name only", `file:zebra`, "nothing", ""},
		{"long line is clipped", `x`, strings.Repeat("x", 400), strings.Repeat("x", 300)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q, err := Parse(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			if got := q.Snippet(docFor("n.md", tc.content)); got != tc.want {
				t.Errorf("Snippet = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSplitScopes(t *testing.T) {
	lines := splitLines("a\r\nb\n\n- c\n- d\ncont\n\ne")
	if got, want := splitBlocks(lines), []string{"a\nb", "- c", "- d\ncont", "e"}; !slices.Equal(got, want) {
		t.Errorf("blocks = %q, want %q", got, want)
	}
	lines = splitLines("pre\n# H1\nx\n## H2\ny")
	if got, want := splitSections(lines, []int{2, 4}), []string{"pre", "# H1\nx", "## H2\ny"}; !slices.Equal(got, want) {
		t.Errorf("sections = %q, want %q", got, want)
	}
}
