package bases

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 3, 10, 15, 4, 5, 0, time.Local)

func testFiles() []*File {
	return []*File{
		{Path: "garden/a.md", Size: 120, MTime: testNow.Add(-48 * time.Hour),
			Frontmatter: map[string]any{"status": "done", "price": 3, "tags": []any{"book", "fiction"}, "due": time.Date(2026, 3, 12, 0, 0, 0, 0, time.Local), "my prop": "x"},
			Tags:        []string{"book", "fiction"},
			Links:       func() []Link { return []Link{{Target: "b", Resolved: "garden/b.md"}, {Target: "missing"}} }},
		{Path: "garden/b.md", Size: 80, MTime: testNow,
			Frontmatter: map[string]any{"status": "todo", "price": 10, "tags": []any{"book"}},
			Tags:        []string{"book", "recipes/soup"}},
		{Path: "garden/sub/c.md", Size: 5, MTime: testNow,
			Frontmatter: map[string]any{"status": "todo", "price": 1.5}},
		{Path: "garden/Zed.md", Size: 5, MTime: testNow, Frontmatter: map[string]any{"price": "n/a", "title": "Hello"}},
		{Path: "img/leaf.png", Size: 900, MTime: testNow},
		{Path: "garden/v.base", Size: 40, MTime: testNow},
		{Path: "top.md", Size: 1, MTime: testNow},
	}
}

func TestQueryEvaluatesFiltersFormulasSortAndLimit(t *testing.T) {
	const src = `
filters:
  and:
    - file.inFolder("garden")
    - file.ext == "md"
formulas:
  double: price * 2
properties:
  note.status:
    displayName: Status
views:
  - type: table
    name: All
    order: [file.name, status, price, formula.double]
    sort:
      - property: price
        direction: DESC
  - type: table
    name: Books
    filters:
      and:
        - file.hasTag("book")
        - price > 2
    order: [file.name, price]
    limit: 1
  - type: cards
    name: Todo
    filters: status == "todo"
`
	b, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	row := func(path string, kv ...string) Row {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] == "<nil>" {
				m[kv[i]] = nil
			} else {
				m[kv[i]] = kv[i+1]
			}
		}
		return Row{Path: path, Values: m}
	}
	tests := []struct {
		view string
		cols []string
		rows []Row
	}{
		{"All", []string{"file name", "Status", "price", "double"}, []Row{
			// A string sorts after numbers, so it leads in descending order.
			row("garden/Zed.md", "file name", "Zed", "Status", "<nil>", "price", "n/a", "double", "<nil>"),
			row("garden/b.md", "file name", "b", "Status", "todo", "price", "10", "double", "20"),
			row("garden/a.md", "file name", "a", "Status", "done", "price", "3", "double", "6"),
			row("garden/sub/c.md", "file name", "c", "Status", "todo", "price", "1.5", "double", "3"),
		}},
		{"Books", []string{"file name", "price"}, []Row{row("garden/a.md", "file name", "a", "price", "3")}},
		{"Todo", []string{"file name"}, []Row{row("garden/b.md", "file name", "b"), row("garden/sub/c.md", "file name", "c")}},
		{"", []string{"file name", "Status", "price", "double"}, nil}, // first view
	}
	for _, tc := range tests {
		t.Run("view "+tc.view, func(t *testing.T) {
			res, err := b.Query(tc.view, testFiles(), testNow)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.Columns, tc.cols) {
				t.Errorf("columns = %v, want %v", res.Columns, tc.cols)
			}
			if tc.rows != nil && !reflect.DeepEqual(res.Rows, tc.rows) {
				t.Errorf("rows = %+v, want %+v", res.Rows, tc.rows)
			}
		})
	}
}

func TestQueryViewLookup(t *testing.T) {
	b, err := Parse([]byte("views:\n  - {type: table, name: One}\n  - {type: list, name: Two}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Views(); !reflect.DeepEqual(got, []ViewInfo{{"One", "table"}, {"Two", "list"}}) {
		t.Fatalf("views = %v", got)
	}
	if res, err := b.Query("two", nil, testNow); err != nil || res.View != "Two" {
		t.Fatalf("case-insensitive lookup = %+v, %v", res, err)
	}
	if _, err := b.Query("nope", nil, testNow); !errors.Is(err, ErrViewNotFound) {
		t.Fatalf("err = %v", err)
	}
	empty, _ := Parse([]byte("filters: 'true'\n"))
	if _, err := empty.Query("", nil, testNow); !errors.Is(err, ErrViewNotFound) {
		t.Fatalf("no views: err = %v", err)
	}
}

// filterNames runs a single-view base with the given filter and returns the
// matching file names in path order.
func filterNames(t *testing.T, filter string) []string {
	t.Helper()
	b, err := Parse([]byte("views:\n  - type: table\n    name: V\n    filters: " + quoteYAML(filter) + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", testFiles(), testNow)
	if err != nil {
		t.Fatalf("%s: %v", filter, err)
	}
	var out []string
	for _, r := range res.Rows {
		out = append(out, r.Values["file name"].(string))
	}
	return out
}

func quoteYAML(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func TestExpressionSemantics(t *testing.T) {
	tests := []struct {
		filter string
		want   []string
	}{
		{`file.ext == "png"`, []string{}},
		{`file.inFolder("garden")`, []string{"Zed", "a", "b", "c"}},
		{`file.inFolder("garden/")`, []string{"Zed", "a", "b", "c"}},
		{`file.inFolder("GARDEN/sub")`, []string{"c"}},
		{`file.inFolder("gard")`, nil},
		{`file.folder == "garden/sub"`, []string{"c"}},
		{`file.hasTag("book")`, []string{"a", "b"}},
		{`file.hasTag("#recipes")`, []string{"b"}},
		{`file.hasTag("fiction", "recipes")`, []string{"a", "b"}},
		{`file.hasTag("rec")`, nil},
		{`file.hasLink("b")`, []string{"a"}},
		{`file.hasLink("[[garden/b.md]]")`, []string{"a"}},
		{`file.hasLink("missing")`, []string{"a"}},
		{`file.hasLink("zzz")`, nil},
		{`file.hasProperty("due")`, []string{"a"}},
		{`file.hasProperty("tags") && status == "todo"`, []string{"b"}},
		{`price >= 3 && price < 10`, []string{"a"}},
		{`price > 2 || file.name == "leaf"`, []string{"a", "b"}},
		{`!(status == "todo") && file.ext == "md" && file.folder == "garden"`, []string{"Zed", "a"}},
		{`status != "todo" && file.name == "top"`, []string{"top"}},
		{`note.status == "done"`, []string{"a"}},
		{`note["my prop"] == "x"`, []string{"a"}},
		{`title.startsWith("He") && title.endsWith("lo")`, []string{"Zed"}},
		{`title.contains("ell")`, []string{"Zed"}},
		{`title.lower() == "hello" && title.upper() == "HELLO"`, []string{"Zed"}},
		{`title.length == 5`, []string{"Zed"}},
		{`title.isEmpty()`, []string{"a", "b", "c", "top"}},
		{`tags.contains("fiction")`, []string{"a"}},
		{`tags.length == 1`, []string{"b"}},
		{`tags.isEmpty()`, []string{"Zed", "c", "top"}},
		{`file.tags.contains("#book")`, []string{"a", "b"}},
		{`file.links.length == 2`, []string{"a"}},
		{`number("3") == price`, []string{"a"}},
		{`number("x") == null`, []string{"Zed", "a", "b", "c", "top"}},
		{`if(price > 5, "big", "small") == "big"`, []string{"b"}},
		{`if(price > 5, true)`, []string{"b"}},
		{`price % 2 == 1`, []string{"a"}},
		{`price * 2 == 6`, []string{"a"}},
		{`price / 0 == null && price == 3`, []string{"a"}},
		{`(price + 1) * 2 == 8`, []string{"a"}},
		{`-price == -3`, []string{"a"}},
		{`"x" + "y" == "xy"`, []string{"Zed", "a", "b", "c", "top"}},
		{`"n" + price == "n3"`, []string{"a"}},
		{`price > "2"`, []string{"Zed"}},
		{`due == date("2026-03-12")`, []string{"a"}},
		{`due > today()`, []string{"a"}},
		{`due > now()`, []string{"a"}},
		{`due > "2026-03-01"`, []string{"a"}},
		{`file.mtime < today()`, []string{"a"}},
		{`file.mtime == now()`, []string{"Zed", "b", "c", "top"}},
		{`file.size > 100`, []string{"a"}},
		{`file.ctime == file.mtime && file.name == "top"`, []string{"top"}},
		{`'single' == "single"`, []string{"Zed", "a", "b", "c", "top"}},
		{`true`, []string{"Zed", "a", "b", "c", "top"}},
		{`null`, nil},
		{`"a\"b" == "a\"b"`, []string{"Zed", "a", "b", "c", "top"}},
	}
	for _, tc := range tests {
		t.Run(tc.filter, func(t *testing.T) {
			got := filterNames(t, tc.filter)
			sortStrings(got)
			want := append([]string(nil), tc.want...)
			sortStrings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestFilterGroupsNest(t *testing.T) {
	b, err := Parse([]byte(`
filters:
  or:
    - file.ext == "png"
    - and:
        - file.inFolder("garden")
        - not:
            - status == "todo"
            - price == 3
views:
  - {type: table, name: V}
`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", testFiles(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Rows {
		got = append(got, r.Path)
	}
	want := []string{"garden/Zed.md"} // not{...} holds when none of its filters hold
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSortOrdersNumbersNumericallyStringsCaselessAndTiesByPath(t *testing.T) {
	files := []*File{
		{Path: "k.md", Frontmatter: map[string]any{"n": 10, "s": "banana"}},
		{Path: "j.md", Frontmatter: map[string]any{"n": 9, "s": "Apple"}},
		{Path: "i.md", Frontmatter: map[string]any{"n": 10, "s": "cherry"}},
		{Path: "h.md", Frontmatter: map[string]any{"s": "apple"}},
		{Path: "g.md", Frontmatter: map[string]any{"n": 2, "s": "Banana"}},
	}
	tests := []struct {
		name string
		sort string
		want []string
	}{
		{"numbers asc, missing last, ties by path", "[{property: n}]", []string{"g", "j", "i", "k", "h"}},
		{"numbers desc, missing still last", "[{property: n, direction: DESC}]", []string{"i", "k", "j", "g", "h"}},
		{"strings case-insensitive", "[{property: s}]", []string{"j", "h", "g", "k", "i"}},
		{"two keys", "[{property: n, direction: DESC}, {property: s, direction: DESC}]", []string{"i", "k", "j", "g", "h"}},
		{"no sort means path order", "[]", []string{"g", "h", "i", "j", "k"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Parse([]byte("views:\n  - {type: table, name: V, sort: " + tc.sort + "}\n"))
			if err != nil {
				t.Fatal(err)
			}
			res, err := b.Query("V", files, testNow)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Rows {
				got = append(got, r.Values["file name"].(string))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenderValues(t *testing.T) {
	tests := []struct {
		in   any
		want string
	}{
		{nil, ""}, {10.0, "10"}, {1.5, "1.5"}, {3.0, "3"}, {1e21, "1000000000000000000000"},
		{true, "true"}, {false, "false"}, {"x", "x"},
		{[]any{"a", 2.0, true, nil}, "a, 2, true, "},
		{time.Date(2026, 1, 2, 0, 0, 0, 0, time.Local), "2026-01-02"},
		{time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local), "2026-01-02T03:04:05"},
		{map[string]any{"k": 1.0}, `{"k":1}`},
	}
	for _, tc := range tests {
		if got := render(tc.in); got != tc.want {
			t.Errorf("render(%#v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormulasChainAndRejectCycles(t *testing.T) {
	files := []*File{{Path: "a.md", Frontmatter: map[string]any{"price": 2}}}
	run := func(src string) (*Result, error) {
		b, err := Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return b.Query("V", files, testNow)
	}
	res, err := run("formulas:\n  a: price + 1\n  b: formula.a * 2\n  label: 'file.name + \"-\" + formula.b'\nviews:\n  - {type: table, name: V, order: [formula.label, formula.b]}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Rows[0].Values; got["label"] != "a-6" || got["b"] != "6" {
		t.Fatalf("values = %v", got)
	}
	_, err = run("formulas:\n  a: formula.b\n  b: formula.a\nviews:\n  - {type: table, name: V, order: [formula.a]}\n")
	if err == nil || !strings.Contains(err.Error(), "refers to itself") {
		t.Fatalf("cycle error = %v", err)
	}
}

func TestDisplayNames(t *testing.T) {
	b, err := Parse([]byte(`
properties:
  status: {displayName: State}
  note.price: {displayName: Cost}
  file.name: {displayName: Title}
formulas: {x: "1"}
views:
  - type: table
    name: V
    order: [file.name, status, note.price, due, formula.x, file.path, file.mtime]
`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", nil, testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Title", "State", "Cost", "due", "x", "file path", "modified time"}
	if !reflect.DeepEqual(res.Columns, want) {
		t.Fatalf("columns = %v, want %v", res.Columns, want)
	}
}

func TestUnsupportedAndInvalidInputIsRejectedWithTheConstruct(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{"unknown function", "views:\n  - {name: V, filters: 'foo(1)'}\n", "unsupported function foo()"},
		{"unknown method", "views:\n  - {name: V, filters: 'title.matches(\"x\")'}\n", "unsupported method .matches()"},
		{"unknown file method", "views:\n  - {name: V, filters: 'file.hasEmbed(\"x\")'}\n", "file.hasEmbed()"},
		{"unknown file property", "views:\n  - {name: V, filters: 'file.embeds'}\n", "file.embeds"},
		{"list literal", "views:\n  - {name: V, filters: 'x == [1]'}\n", "list literals"},
		{"regex", "views:\n  - {name: V, filters: '/a/.test(x)'}\n", "regular expressions"},
		{"arrow", "views:\n  - {name: V, filters: 'x.map(v => v)'}\n", "arrow functions"},
		{"assignment", "views:\n  - {name: V, filters: 'x = 1'}\n", "use =="},
		{"unterminated string", "views:\n  - {name: V, filters: 'x == \"a'}\n", "unterminated"},
		{"trailing garbage", "views:\n  - {name: V, filters: 'x == 1 2'}\n", "unexpected"},
		{"empty", "views:\n  - {name: V, filters: ' '}\n", "empty expression"},
		{"this", "views:\n  - {name: V, filters: 'this.x == 1'}\n", "unsupported"},
		{"unknown formula in order", "views:\n  - {name: V, order: [formula.nope]}\n", `unknown formula "formula.nope"`},
		{"unknown file property in order", "views:\n  - {name: V, order: [file.nope]}\n", "file.nope"},
		{"broken formula", "formulas: {f: 'price +'}\nviews:\n  - {name: V, order: [formula.f]}\n", "price +"},
		{"unknown filter group", "filters: {xor: ['a']}\nviews:\n  - {name: V}\n", `unsupported filter group "xor"`},
		{"filter list", "filters: ['a']\nviews:\n  - {name: V}\n", "unsupported filter construct"},
	}
	files := testFiles()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Parse([]byte(tc.src))
			if err == nil {
				_, err = b.Query("V", files, testNow)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if errors.Is(err, ErrViewNotFound) {
				t.Fatalf("must not be a view-not-found error: %v", err)
			}
		})
	}
	for _, src := range []string{"views: 3", "views: [1]", "views:\n  - {sort: [{property: x, direction: SIDEWAYS}]}", "views:\n  - {limit: -1}", "views:\n  - {order: [1]}", "{:", "formulas: [1]"} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("Parse(%q) succeeded", src)
		}
	}
}

func TestParseToleratesUnsupportedViewKeys(t *testing.T) {
	b, err := Parse([]byte("views:\n  - type: table\n    name: V\n    groupBy: {property: status, direction: ASC}\n    summaries: {price: Sum}\n    columnSize: {file.name: 200}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := b.Query("V", testFiles(), testNow); err != nil || len(res.Rows) != 5 {
		t.Fatalf("rows = %v, err = %v", res, err)
	}
}

func TestQueryRendersBuiltInPropertiesAndMissingValues(t *testing.T) {
	files := []*File{
		{Path: "probe/bases/d.md", Size: 106, MTime: testNow,
			Frontmatter: map[string]any{"status": "todo", "price": 7, "due": time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), "flag": true, "list": []any{"x", "y"}, "tags": []any{"game", "game/board"}},
			Tags:        []string{"inline", "game", "game/board"}},
		{Path: "probe/bases/a.md", Size: 50, MTime: testNow,
			Frontmatter: map[string]any{"status": "done", "price": 3, "tags": []any{"book", "fiction"}},
			Tags:        []string{"book", "fiction"}},
	}
	b, err := Parse([]byte("views:\n  - type: table\n    name: V\n    order: [file.name, file.basename, file.path, file.folder, file.ext, file.size, file.tags, tags, due, flag, list, missing]\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", files, testNow)
	if err != nil {
		t.Fatal(err)
	}
	wantCols := []string{"file name", "file base name", "file path", "folder", "file extension", "file size", "file tags", "tags", "due", "flag", "list", "missing"}
	if !reflect.DeepEqual(res.Columns, wantCols) {
		t.Fatalf("columns = %v", res.Columns)
	}
	want := []Row{
		{Path: "probe/bases/a.md", Values: map[string]any{"file name": "a", "file base name": "a", "file path": "probe/bases/a.md", "folder": "probe/bases", "file extension": "md", "file size": "50",
			"file tags": "#book, #fiction", "tags": "#book, #fiction", "due": nil, "flag": nil, "list": nil, "missing": nil}},
		{Path: "probe/bases/d.md", Values: map[string]any{"file name": "d", "file base name": "d", "file path": "probe/bases/d.md", "folder": "probe/bases", "file extension": "md", "file size": "106",
			"file tags": "#inline, #game, #game/board", "tags": "#game, #game/board", "due": "2026-12-24", "flag": "true", "list": "x, y", "missing": nil}},
	}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Fatalf("rows = %+v\nwant   %+v", res.Rows, want)
	}
}

func TestQueryRendersEmptyListsAsNull(t *testing.T) {
	files := []*File{
		{Path: "n.md", Frontmatter: map[string]any{"tags": []any{}, "list": []any{}}},
		{Path: "t.md", Frontmatter: map[string]any{"tags": []any{"x"}}, Tags: []string{"x"}},
	}
	b, err := Parse([]byte("views:\n  - {type: table, name: V, order: [file.tags, tags, list]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", files, testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []Row{
		{Path: "n.md", Values: map[string]any{"file tags": nil, "tags": nil, "list": nil}},
		{Path: "t.md", Values: map[string]any{"file tags": "#x", "tags": "#x", "list": nil}},
	}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Fatalf("rows = %+v\nwant   %+v", res.Rows, want)
	}
}

func TestQueryIgnoresNonNoteFilesEvenWhenFilterMatchesThem(t *testing.T) {
	b, err := Parse([]byte("filters: 'file.ext == \"png\" || file.ext == \"base\" || file.ext == \"md\"'\nviews:\n  - {type: table, name: V}\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query("V", []*File{{Path: "d/m.md"}, {Path: "d/leaf.png"}, {Path: "d/v.base"}}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0].Path != "d/m.md" {
		t.Fatalf("rows = %+v, want only d/m.md", res.Rows)
	}
}
