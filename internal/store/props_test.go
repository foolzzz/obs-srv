package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

const pp = "codex-mem/garden.md"

func propSet(sha string, name string, v any) api.Op {
	return api.Op{Op: api.OpPropSet, Path: pp, SHA256: ptr(sha), Name: name, Value: v}
}

func TestPropSetRewritesOnlyTheKeyBlock(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		key     string
		value   any
		want    string
		wantErr bool
	}{
		{"no frontmatter creates one", "# Tomato\n", "status", "growing", "---\nstatus: growing\n---\n# Tomato\n", false},
		{"no frontmatter keeps CRLF", "# Tomato\r\nbody\r\n", "status", "growing", "---\r\nstatus: growing\r\n---\r\n# Tomato\r\nbody\r\n", false},
		{"append before closing fence", "---\ntitle: Tomato\n---\nbody\n", "status", "growing", "---\ntitle: Tomato\nstatus: growing\n---\nbody\n", false},
		{"replace first key", "---\ntitle: Tomato\nstatus: old\n---\nbody\n", "title", "Basil", "---\ntitle: Basil\nstatus: old\n---\nbody\n", false},
		{"replace last key", "---\ntitle: Tomato\nstatus: old\n---\nbody\n", "status", "new", "---\ntitle: Tomato\nstatus: new\n---\nbody\n", false},
		{"comments and blank lines stay", "---\n# keep me\ntitle: Tomato # trailing\n\nstatus: old\n# tail\n---\nbody\n", "status", "new", "---\n# keep me\ntitle: Tomato # trailing\n\nstatus: new\n# tail\n---\nbody\n", false},
		{"CRLF file stays CRLF", "---\r\ntitle: Tomato\r\n---\r\nbody\r\n", "status", "ok", "---\r\ntitle: Tomato\r\nstatus: ok\r\n---\r\nbody\r\n", false},
		{"CRLF replace", "---\r\ntitle: Tomato\r\nstatus: a\r\n---\r\n", "title", "B", "---\r\ntitle: B\r\nstatus: a\r\n---\r\n", false},
		{"chinese key and value", "---\n标题: 旧\n---\n", "标题", "番茄", "---\n标题: 番茄\n---\n", false},
		{"string that looks like a number is quoted", "---\n---\n", "zip", "01234", "---\nzip: \"01234\"\n---\n", false},
		{"string that looks like a bool is quoted", "---\n---\n", "flag", "true", "---\nflag: \"true\"\n---\n", false},
		{"string with colon is quoted", "---\n---\n", "note", "a: b", "---\nnote: \"a: b\"\n---\n", false},
		{"integer float renders without decimals", "---\n---\n", "count", float64(3), "---\ncount: 3\n---\n", false},
		{"json number", "---\n---\n", "count", json.Number("42"), "---\ncount: 42\n---\n", false},
		{"fraction", "---\n---\n", "ratio", 1.5, "---\nratio: 1.5\n---\n", false},
		{"bool", "---\n---\n", "done", true, "---\ndone: true\n---\n", false},
		{"new list is block", "---\ntitle: T\n---\n", "tags", []any{"garden", "番茄", 3, false}, "---\ntitle: T\ntags:\n  - garden\n  - 番茄\n  - 3\n  - false\n---\n", false},
		{"new list follows an existing flow list", "---\nother: [a]\n---\n", "tags", []any{"x", "y"}, "---\nother: [a]\ntags: [x, y]\n---\n", false},
		{"new list stays block next to a block list", "---\nother:\n  - a\n---\n", "tags", []any{"x"}, "---\nother:\n  - a\ntags:\n  - x\n---\n", false},
		{"new list in a note without frontmatter", "body\n", "tags", []any{"x"}, "---\ntags:\n  - x\n---\nbody\n", false},
		{"block list items keep commas plain", "---\n---\n", "tags", []any{"a, b", "c"}, "---\ntags:\n  - a, b\n  - c\n---\n", false},
		{"flow list items with commas are quoted", "---\nother: [a]\n---\n", "tags", []any{"a, b", "c", "d]"}, "---\nother: [a]\ntags: [\"a, b\", c, \"d]\"]\n---\n", false},
		{"yes no on off stay plain", "---\n---\n", "tags", []any{"y", "n", "yes", "no", "on", "off"}, "---\ntags:\n  - y\n  - n\n  - yes\n  - no\n  - on\n  - off\n---\n", false},
		{"empty list", "---\n---\n", "tags", []any{}, "---\ntags: []\n---\n", false},
		{"flow list replaced by flow list", "---\ntags: [a, b]\ntitle: T\n---\n", "tags", []any{"x"}, "---\ntags: [x]\ntitle: T\n---\n", false},
		{"block list stays block", "---\ntags:\n  - a\n  - b\ntitle: T\n---\n", "tags", []any{"x", "yy", "z"}, "---\ntags:\n  - x\n  - yy\n  - z\ntitle: T\n---\n", false},
		{"block list keeps its indentation", "---\ntags:\n    - a\ntitle: T\n---\n", "tags", []any{"x", "yy"}, "---\ntags:\n    - x\n    - yy\ntitle: T\n---\n", false},
		{"block list at column zero", "---\ntags:\n- a\n- b\ntitle: T\n---\n", "tags", []any{"x"}, "---\ntags:\n- x\ntitle: T\n---\n", false},
		{"block list replaced by scalar", "---\ntags:\n  - a\n  - b\ntitle: T\n---\n", "tags", "solo", "---\ntags: solo\ntitle: T\n---\n", false},
		{"block list CRLF", "---\r\ntags:\r\n  - a\r\n---\r\n", "tags", []any{"x", "yy"}, "---\r\ntags:\r\n  - x\r\n  - yy\r\n---\r\n", false},
		{"scalar replaced by block list", "---\ntags: a\n---\n", "tags", []string{"x", "yy"}, "---\ntags:\n  - x\n  - yy\n---\n", false},
		{"scalar replaced by list follows other flow list", "---\ntags: a\nother: [q]\n---\n", "tags", []string{"x", "yy"}, "---\ntags: [x, yy]\nother: [q]\n---\n", false},
		{"literal block scalar replaced", "---\nsummary: |\n  line one\n  line two\ntitle: T\n---\n", "summary", "short", "---\nsummary: short\ntitle: T\n---\n", false},
		{"multiline value uses a block scalar", "---\n---\n", "summary", "one\ntwo", "---\nsummary: |-\n  one\n  two\n---\n", false},
		{"folded scalar with blank line replaced", "---\nsummary: >\n  a\n\n  b\ntitle: T\n---\n", "summary", "s", "---\nsummary: s\ntitle: T\n---\n", false},
		{"trailing blank lines after the block stay", "---\ntags:\n  - a\n\ntitle: T\n---\n", "tags", []any{"x"}, "---\ntags:\n  - x\n\ntitle: T\n---\n", false},
		{"quoted key is matched", "---\n\"title\": old\n---\n", "title", "new", "---\ntitle: new\n---\n", false},
		{"key prefix is not the key", "---\ntitle2: x\n---\n", "title", "yy", "---\ntitle2: x\ntitle: yy\n---\n", false},
		{"nested key is not top-level", "---\nmeta:\n  title: x\n---\n", "title", "yy", "---\nmeta:\n  title: x\ntitle: yy\n---\n", false},
		{"unterminated frontmatter is plain text", "---\ntitle: x\nbody\n", "a", "b", "---\na: b\n---\n---\ntitle: x\nbody\n", false},
		{"null rejected", "x\n", "a", nil, "", true},
		{"object rejected", "x\n", "a", map[string]any{"k": 1}, "", true},
		{"nested list rejected", "x\n", "a", []any{[]any{"x"}}, "", true},
		{"list of objects rejected", "x\n", "a", []any{map[string]any{"k": 1}}, "", true},
		{"null item rejected", "x\n", "a", []any{nil}, "", true},
		{"empty name rejected", "x\n", "", "v", "", true},
		{"colon in name rejected", "x\n", "a:b", "v", "", true},
		{"newline in name rejected", "x\n", "a\nb", "v", "", true},
		{"name needing quotes rejected", "x\n", "true", "v", "", true},
		{"name with leading indicator rejected", "x\n", "#a", "v", "", true},
		{"name with leading space rejected", "x\n", " a", "v", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{pp: tt.in})
			before := e.head()
			_, err := e.apply("alice", "set prop", propSet(e.sha(pp), tt.key, tt.value))
			if tt.wantErr {
				wantCode(t, err, api.CodeBadRequest)
				if e.read(pp) != tt.in || e.head() != before {
					t.Fatal("rejected op changed the vault")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := e.read(pp); got != tt.want {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestPropSetKeepsUnrelatedLinesByteIdentical(t *testing.T) {
	in := "---\r\n# c1\r\ntitle: \"Tomato  guide\"   # why\r\ntags:\r\n  - a\r\n\r\naliases: [x,   y]\r\n---\r\n\r\n# Body  \r\ntext\twith tab\r\n"
	e := newEnv(t, map[string]string{pp: in})
	e.mustApply("alice", "r", propSet(e.sha(pp), "tags", []any{"b"}))
	got := e.read(pp)
	want := strings.Replace(in, "tags:\r\n  - a\r\n", "tags:\r\n  - b\r\n", 1)
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestPropSetRewritesLongFlowListOnOneLine(t *testing.T) {
	var items []any
	for i := 0; i < 40; i++ {
		items = append(items, "item-number-"+strings.Repeat("x", 5))
	}
	out, err := setProperty([]byte("---\nother: [a]\n---\n"), "tags", items)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "\n"); n != 4 {
		t.Fatalf("flow list spans %d lines: %q", n, out)
	}
}

func TestPropRemove(t *testing.T) {
	tests := []struct {
		name string
		in   string
		key  string
		want string
		code api.ErrorCode
	}{
		{"middle key", "---\na: 1\nb: 2\nc: 3\n---\nbody\n", "b", "---\na: 1\nc: 3\n---\nbody\n", ""},
		{"first key", "---\na: 1\nb: 2\n---\nbody\n", "a", "---\nb: 2\n---\nbody\n", ""},
		{"last key", "---\na: 1\nb: 2\n---\nbody\n", "b", "---\na: 1\n---\nbody\n", ""},
		{"only key removes fences", "---\na: 1\n---\nbody\n", "a", "body\n", ""},
		{"only key with block list removes fences", "---\ntags:\n  - x\n  - y\n---\n\nbody\n", "tags", "\nbody\n", ""},
		{"only key CRLF", "---\r\na: 1\r\n---\r\nbody\r\n", "a", "body\r\n", ""},
		{"block with continuation lines", "---\nsummary: |\n  one\n\n  two\nb: 2\n---\n", "summary", "---\nb: 2\n---\n", ""},
		{"comment remaining keeps fences", "---\n# note\na: 1\n---\nbody\n", "a", "---\n# note\n---\nbody\n", ""},
		{"comments around stay", "---\n# before\na: 1\n# after\nb: 2\n---\n", "a", "---\n# before\n# after\nb: 2\n---\n", ""},
		{"chinese key", "---\n标签: [a]\n名称: x\n---\n", "标签", "---\n名称: x\n---\n", ""},
		{"CRLF middle", "---\r\na: 1\r\nb: 2\r\n---\r\n", "a", "---\r\nb: 2\r\n---\r\n", ""},
		{"absent key", "---\na: 1\n---\n", "zz", "", api.CodeNotFound},
		{"nested key is absent", "---\nmeta:\n  zz: 1\n---\n", "zz", "", api.CodeNotFound},
		{"no frontmatter", "body\n", "a", "", api.CodeNotFound},
		{"empty name", "---\na: 1\n---\n", "", "", api.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{pp: tt.in})
			before := e.head()
			_, err := e.apply("alice", "rm prop", api.Op{Op: api.OpPropRemove, Path: pp, SHA256: ptr(e.sha(pp)), Name: tt.key})
			if tt.code != "" {
				wantCode(t, err, tt.code)
				if e.read(pp) != tt.in || e.head() != before {
					t.Fatal("rejected op changed the vault")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := e.read(pp); got != tt.want {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestTaskStatus(t *testing.T) {
	const doc = "---\ntitle: T\n- [ ] not a task\n---\n" + // 1-4
		"- [ ] dash\n" + // 5
		"* [ ] star\n" + // 6
		"+ [x] plus\n" + // 7
		"1. [ ] dot\n" + // 8
		"2) [ ] paren\n" + // 9
		"  - [ ] indented\n" + // 10
		"> - [ ] quoted\n" + // 11
		">> 3. [ ] double quoted\n" + // 12
		"- [ ]\n" + // 13
		"- [ ]no space\n" + // 14
		"-  [ ] two spaces\n" + // 15
		"- [] empty\n" + // 16
		"plain [ ] text\n" + // 17
		"```go\n" + // 18
		"- [ ] in code\n" + // 19
		"```\n" + // 20
		"- [ ] after code\n" + // 21
		"~~~~\n" + // 22
		"```\n" + // 23
		"- [ ] in tilde fence\n" + // 24
		"~~~~~\n" + // 25
		"- [ ] after tilde\n" + // 26
		"- [ ] 番茄 done\n" + // 27
		"# Notes\n" + // 28
		"\n" + // 29
		"    - [ ] indented code\n" // 30
	tests := []struct {
		name   string
		line   int
		status string
		want   string // expected replacement of the line, "" when rejected
	}{
		{"dash", 5, "x", "- [x] dash"},
		{"star", 6, "-", "* [-] star"},
		{"plus back to todo", 7, " ", "+ [ ] plus"},
		{"ordered dot", 8, "x", "1. [x] dot"},
		{"ordered paren", 9, "/", "2) [/] paren"},
		{"indented", 10, "x", "  - [x] indented"},
		{"quoted", 11, "x", "> - [x] quoted"},
		{"double quoted ordered", 12, "x", ">> 3. [x] double quoted"},
		{"end of line", 13, "x", "- [x]"},
		{"unicode status", 27, "✓", "- [✓] 番茄 done"},
		{"after a closed fence", 21, "x", "- [x] after code"},
		{"after a tilde fence", 26, "x", "- [x] after tilde"},
		{"inside frontmatter", 3, "x", ""},
		{"frontmatter fence", 4, "x", ""},
		{"no space after bracket", 14, "x", ""},
		{"two spaces after bullet", 15, "x", ""},
		{"empty brackets", 16, "x", ""},
		{"plain text", 17, "x", ""},
		{"inside code block", 19, "x", ""},
		{"inside tilde fence", 24, "x", ""},
		{"inside indented code block", 30, "x", ""},
		{"line zero", 0, "x", ""},
		{"line past end", 99, "x", ""},
		{"empty status", 5, "", ""},
		{"two character status", 5, "xx", ""},
		{"closing bracket status", 5, "]", ""},
		{"newline status", 5, "\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{pp: doc})
			_, err := e.apply("alice", "task", api.Op{Op: api.OpTask, Path: pp, SHA256: ptr(e.sha(pp)), Line: tt.line, Status: tt.status})
			if tt.want == "" {
				wantCode(t, err, api.CodeBadRequest)
				if e.read(pp) != doc {
					t.Fatal("rejected op changed the file")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(doc, "\n")
			lines[tt.line-1] = tt.want
			if got := e.read(pp); got != strings.Join(lines, "\n") {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestTaskKeepsCRLFAndMissingFinalNewline(t *testing.T) {
	in := "intro\r\n- [ ] a\r\n- [ ] b"
	e := newEnv(t, map[string]string{pp: in})
	e.mustApply("alice", "r", api.Op{Op: api.OpTask, Path: pp, SHA256: ptr(e.sha(pp)), Line: 3, Status: "x"})
	if got := e.read(pp); got != "intro\r\n- [ ] a\r\n- [x] b" {
		t.Fatalf("got %q", got)
	}
	e.mustApply("alice", "r", api.Op{Op: api.OpTask, Path: pp, SHA256: ptr(e.sha(pp)), Line: 2, Status: "x"})
	if got := e.read(pp); got != "intro\r\n- [x] a\r\n- [x] b" {
		t.Fatalf("got %q", got)
	}
}

func TestPropAndTaskOpsNeedFreshSHA(t *testing.T) {
	ops := map[string]func(sha *string) api.Op{
		"prop_set": func(s *string) api.Op { return api.Op{Op: api.OpPropSet, Path: pp, SHA256: s, Name: "a", Value: "b"} },
		"prop_rm":  func(s *string) api.Op { return api.Op{Op: api.OpPropRemove, Path: pp, SHA256: s, Name: "a"} },
		"task":     func(s *string) api.Op { return api.Op{Op: api.OpTask, Path: pp, SHA256: s, Line: 3, Status: "x"} },
	}
	const in = "---\na: 1\n---\n- [ ] t\n"
	for name, mk := range ops {
		for label, sha := range map[string]*string{"missing": nil, "stale": ptr(strings.Repeat("0", 64))} {
			t.Run(name+" "+label, func(t *testing.T) {
				e := newEnv(t, map[string]string{pp: in})
				before := e.head()
				_, err := e.apply("alice", "r", mk(sha))
				wantCode(t, err, api.CodeConflict)
				if e.read(pp) != in || e.head() != before {
					t.Fatal("conflicting op changed the vault")
				}
			})
		}
	}
	t.Run("missing file", func(t *testing.T) {
		e := newEnv(t, map[string]string{"codex-mem/seed.md": "x\n"})
		_, err := e.apply("alice", "r", api.Op{Op: api.OpPropSet, Path: pp, SHA256: ptr("x"), Name: "a", Value: "b"})
		wantCode(t, err, api.CodeNotFound)
	})
	t.Run("non-markdown file", func(t *testing.T) {
		e := newEnv(t, map[string]string{"codex-mem/x.base": "x\n"})
		_, err := e.apply("alice", "r", api.Op{Op: api.OpPropSet, Path: "codex-mem/x.base", SHA256: ptr(e.sha("codex-mem/x.base")), Name: "a", Value: "b"})
		wantCode(t, err, api.CodeBadRequest)
	})
}

func TestBatchMixesPropTaskAndEditOnOneFile(t *testing.T) {
	in := "---\ntitle: Tomato\n---\n# Plan\n- [ ] water\n- [ ] prune\n"
	e := newEnv(t, map[string]string{pp: in, "codex-mem/other.md": "o\n"})
	before := e.head()
	sha := e.sha(pp)
	r := e.mustApply("alice", "plan update",
		api.Op{Op: api.OpPropSet, Path: pp, SHA256: ptr(sha), Name: "status", Value: "growing"},
		// Line numbers refer to the content as left by the previous ops: the
		// new property shifted the task down by one line.
		api.Op{Op: api.OpTask, Path: pp, Line: 6, Status: "x"},
		api.Op{Op: api.OpEdit, Path: pp, Old: "# Plan", New: "# Plan v2"},
		api.Op{Op: api.OpPropSet, Path: pp, Name: "tags", Value: []any{"a", "b"}},
		api.Op{Op: api.OpPropRemove, Path: pp, Name: "title"},
	)
	want := "---\nstatus: growing\ntags:\n  - a\n  - b\n---\n# Plan v2\n- [x] water\n- [ ] prune\n"
	if got := e.read(pp); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if len(r.Results) != 5 || r.Results[4].SHA256 != shaHex([]byte(want)) {
		t.Fatalf("results = %+v", r.Results)
	}
	if r.Commit == "" || r.Commit == before || e.head() != r.Commit {
		t.Fatalf("commit = %q", r.Commit)
	}
	if n := e.gitRun("rev-list", "--count", before+"..HEAD"); n != "1" {
		t.Fatalf("batch produced %s commits", n)
	}
	if got := e.gitRun("log", "-1", "--format=%an|%ae|%s|%b"); got != "alice|alice@obs-srv.local|codex-mem: plan update|Obs-Srv-Caller: alice" {
		t.Fatalf("log = %q", got)
	}
}

func TestBatchFailureLeavesFileUntouched(t *testing.T) {
	in := "---\na: 1\n---\n- [ ] t\n"
	e := newEnv(t, map[string]string{pp: in})
	before := e.head()
	_, err := e.apply("alice", "r",
		api.Op{Op: api.OpPropSet, Path: pp, SHA256: ptr(e.sha(pp)), Name: "b", Value: 2},
		api.Op{Op: api.OpTask, Path: pp, Line: 1, Status: "x"},
	)
	wantCode(t, err, api.CodeBadRequest)
	if e.read(pp) != in || e.head() != before {
		t.Fatal("failed batch changed the vault")
	}
}

func TestPropSetNoOpMakesNoCommit(t *testing.T) {
	in := "---\na: 1\n---\n"
	e := newEnv(t, map[string]string{pp: in})
	before := e.head()
	r := e.mustApply("alice", "same", propSet(e.sha(pp), "a", 1))
	if r.Commit != "" || e.head() != before {
		t.Fatalf("commit = %q", r.Commit)
	}
}

func TestPropSetScalarQuoting(t *testing.T) {
	tests := []struct {
		value, want string
	}{
		{"plain text", "plain text"},
		{"y", "y"}, {"n", "n"}, {"yes", "yes"}, {"no", "no"}, {"on", "on"}, {"off", "off"},
		{"null", `"null"`}, {"Null", `"Null"`}, {"NULL", `"NULL"`}, {"~", `"~"`}, {"", `""`},
		{"true", `"true"`}, {"False", `"False"`}, {"TRUE", `"TRUE"`},
		{"12", `"12"`}, {"-3", `"-3"`}, {"1.5", `"1.5"`}, {"1e3", `"1e3"`}, {"0x1F", `"0x1F"`}, {"0o17", `"0o17"`},
		{".inf", `".inf"`}, {"-.inf", `"-.inf"`}, {".NaN", `".NaN"`},
		{"1.2.3", "1.2.3"}, {"0x", "0x"},
		{"a: b", `"a: b"`}, {"a #b", `"a #b"`}, {"a#b", "a#b"}, {"trail:", `"trail:"`}, {"a:b", "a:b"},
		{" lead", `" lead"`}, {"trail ", `"trail "`},
		{"- x", `"- x"`}, {"? x", `"? x"`}, {"[x]", `"[x]"`}, {"{x}", `"{x}"`}, {"&a", `"&a"`}, {"*a", `"*a"`},
		{"!a", `"!a"`}, {"|a", `"|a"`}, {">a", `">a"`}, {"'a'", `"'a'"`}, {`"a"`, `"\"a\""`}, {"%a", `"%a"`},
		{"@a", `"@a"`}, {"`a", "\"`a\""}, {"#a", `"#a"`}, {",a", `",a"`},
		{`say "hi": now`, `"say \"hi\": now"`}, {`a: b\c`, `"a: b\\c"`},
		{"2026-03-10", "2026-03-10"}, {"番茄: 好", `"番茄: 好"`}, {"it's", "it's"},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			out, err := setProperty([]byte("---\n---\n"), "k", tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if want := "---\nk: " + tt.want + "\n---\n"; string(out) != want {
				t.Fatalf("got %q, want %q", out, want)
			}
		})
	}
}
