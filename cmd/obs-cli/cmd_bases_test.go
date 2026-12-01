package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func basesFakeServer(t *testing.T) *fakeServer {
	f := newFakeServer(t)
	f.responses[api.PathBases] = api.PathsResponse{Paths: []string{"garden/a.base", "garden/b.base"}}
	f.responses[api.PathBaseViews] = api.BaseViewsResponse{Path: "garden/a.base", Views: []api.BaseView{{Name: "All", Type: "table"}, {Name: "Todo list", Type: "cards"}}}
	f.responses[api.PathBaseQuery] = api.BaseQueryResponse{
		Path: "garden/a.base", View: "All", Columns: []string{"file name", "Status", "price"},
		Rows: []api.BaseRow{
			{Path: "garden/shelf/b.md", Values: map[string]any{"file name": "b", "Status": "todo", "price": "10"}},
			{Path: "garden/shelf/番茄.md", Values: map[string]any{"file name": "番茄", "Status": "a\tb\nc", "price": ""}},
		},
	}
	return f
}

func TestBaseCommandRequests(t *testing.T) {
	tests := []struct {
		name string
		args []string
		path string
		want map[string]any
	}{
		{"bases", []string{"bases"}, api.PathBases, map[string]any{}},
		{"views", []string{"base:views", "garden/a.base"}, api.PathBaseViews, map[string]any{"path": "garden/a.base"}},
		{"query first view", []string{"base:query", "garden/a.base"}, api.PathBaseQuery, map[string]any{"path": "garden/a.base"}},
		{"query named view", []string{"base:query", "garden/a.base", "--view", "Todo list", "--format", "tsv"}, api.PathBaseQuery,
			map[string]any{"path": "garden/a.base", "view": "Todo list"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := basesFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			got := f.body(t)
			if got == nil {
				got = map[string]any{}
			}
			if f.last.URL.Path != tt.path || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("request %s %#v, want %s %#v", f.last.URL.Path, got, tt.path, tt.want)
			}
		})
	}
}

func TestBaseCommandOutput(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"bases", []string{"bases"}, "garden/a.base\ngarden/b.base\n"},
		{"views", []string{"base:views", "garden/a.base"}, "All        table\nTodo list  cards\n"},
		{"query table aligns columns with path first", []string{"base:query", "garden/a.base"},
			"path                file name  Status  price\n" +
				"garden/shelf/b.md   b          todo    10\n" +
				"garden/shelf/番茄.md  番茄         a b c   \n"},
		{"query tsv", []string{"base:query", "garden/a.base", "--format", "tsv"},
			"file name\tStatus\tprice\nb\ttodo\t10\n番茄\ta b c\t\n"},
		{"query paths", []string{"base:query", "garden/a.base", "--format=paths"}, "garden/shelf/b.md\ngarden/shelf/番茄.md\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := basesFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			if r.stdout != tt.want {
				t.Fatalf("stdout:\n%q\nwant:\n%q", r.stdout, tt.want)
			}
		})
	}
}

func TestBaseQueryJSONAndEmptyResults(t *testing.T) {
	f := basesFakeServer(t)
	r := runCLI(t, t.TempDir(), connEnv(f), "", "base:query", "garden/a.base", "--json")
	if r.code != exitOK || !strings.Contains(r.stdout, `"columns"`) || !strings.Contains(r.stdout, `"file name": "b"`) {
		t.Fatalf("exit %d stdout %s stderr %s", r.code, r.stdout, r.stderr)
	}
	f.responses[api.PathBaseQuery] = api.BaseQueryResponse{Columns: []string{"file name"}}
	if r := runCLI(t, t.TempDir(), connEnv(f), "", "base:query", "x.base"); r.stdout != "no rows\n" {
		t.Fatalf("stdout %q", r.stdout)
	}
	f.responses[api.PathBaseViews] = api.BaseViewsResponse{}
	if r := runCLI(t, t.TempDir(), connEnv(f), "", "base:views", "x.base"); r.stdout != "no views\n" {
		t.Fatalf("stdout %q", r.stdout)
	}
}

func TestBaseCommandUsageErrors(t *testing.T) {
	tests := [][]string{
		{"bases", "extra"},
		{"base:views"},
		{"base:views", "a.base", "b.base"},
		{"base:query"},
		{"base:query", "a.base", "--format", "xml"},
		{"base:query", "a.base", "--bogus"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f := basesFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", args...)
			if r.code != exitUsage {
				t.Fatalf("exit %d, want usage error; stderr %s", r.code, r.stderr)
			}
		})
	}
}
