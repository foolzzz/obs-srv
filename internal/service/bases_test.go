package service

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const probeD = "---\nstatus: todo\nprice: 7\ndue: 2026-12-24\nflag: true\nlist: [x, y]\ntags: [game, game/board]\n---\n# D #inline\n"

const gardenBase = `filters:
  and:
    - file.inFolder("garden/shelf")
    - file.ext == "md"
formulas:
  double: price * 2
properties:
  note.status:
    displayName: Status
views:
  - type: table
    name: All
    order:
      - file.name
      - status
      - price
      - formula.double
    sort:
      - property: price
        direction: DESC
  - type: table
    name: Books
    filters:
      and:
        - file.hasTag("book")
        - price > 2
    order:
      - file.name
      - price
    limit: 1
  - type: cards
    name: Todo
    filters: status == "todo"
`

// basesService serves a temporary vault holding a few fictional notes and
// the given files (path -> content).
func basesService(t *testing.T, extra map[string]string) *Service {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"garden/shelf/a.md": "---\nstatus: done\nprice: 3\ntags: [book, fiction]\n---\nA tale of tomatoes. See [[b]].\n",
		"garden/shelf/b.md": "---\nstatus: todo\nprice: 10\ntags: [book]\n---\nBeans.\n",
		"garden/shelf/c.md": "---\nstatus: todo\nprice: 1.5\n---\nHerbs.\n",
		"garden/shelf.base": gardenBase,
		"garden/other.base": "views: []\n",
		"garden/notes.txt":  "not a base\n",
		"probe/d.md":        probeD,
	}
	for p, c := range extra {
		files[p] = c
	}
	for p, c := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	ix := index.New(root, zs)
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(d *Deps) { d.Index, d.Spaces, d.Root = ix, zs, root }).svc
}

func TestBasesListsBaseFilesSorted(t *testing.T) {
	s := basesService(t, map[string]string{"Archive.BASE": "views: []\n"})
	resp, err := s.Bases(asCaller("alice"), api.BasesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Archive.BASE", "garden/other.base", "garden/shelf.base"}
	if !reflect.DeepEqual(resp.Paths, want) {
		t.Fatalf("paths = %v, want %v", resp.Paths, want)
	}
}

func TestBaseViewsListsNameAndType(t *testing.T) {
	s := basesService(t, nil)
	resp, err := s.BaseViews(asCaller("alice"), api.BaseViewsRequest{Path: "garden/shelf.base"})
	if err != nil {
		t.Fatal(err)
	}
	want := []api.BaseView{{Name: "All", Type: "table"}, {Name: "Books", Type: "table"}, {Name: "Todo", Type: "cards"}}
	if resp.Path != "garden/shelf.base" || !reflect.DeepEqual(resp.Views, want) {
		t.Fatalf("got %+v", resp)
	}
	other, err := s.BaseViews(asCaller("alice"), api.BaseViewsRequest{Path: "Garden/Other.base"})
	if err != nil || other.Path != "garden/other.base" || other.Views == nil || len(other.Views) != 0 {
		t.Fatalf("empty base: %+v, %v", other, err)
	}
}

func TestBaseQueryMatchesObservedViews(t *testing.T) {
	s := basesService(t, nil)
	tests := []struct {
		view string
		cols []string
		rows []api.BaseRow
	}{
		{"All", []string{"file name", "Status", "price", "double"}, []api.BaseRow{
			{Path: "garden/shelf/b.md", Values: map[string]any{"file name": "b", "Status": "todo", "price": "10", "double": "20"}},
			{Path: "garden/shelf/a.md", Values: map[string]any{"file name": "a", "Status": "done", "price": "3", "double": "6"}},
			{Path: "garden/shelf/c.md", Values: map[string]any{"file name": "c", "Status": "todo", "price": "1.5", "double": "3"}},
		}},
		{"", []string{"file name", "Status", "price", "double"}, nil},
		{"Books", []string{"file name", "price"}, []api.BaseRow{
			{Path: "garden/shelf/a.md", Values: map[string]any{"file name": "a", "price": "3"}},
		}},
		{"Todo", []string{"file name"}, []api.BaseRow{
			{Path: "garden/shelf/b.md", Values: map[string]any{"file name": "b"}},
			{Path: "garden/shelf/c.md", Values: map[string]any{"file name": "c"}},
		}},
	}
	for _, tc := range tests {
		t.Run("view "+tc.view, func(t *testing.T) {
			resp, err := s.BaseQuery(asCaller("alice"), api.BaseQueryRequest{Path: "garden/shelf.base", View: tc.view})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(resp.Columns, tc.cols) {
				t.Errorf("columns = %v, want %v", resp.Columns, tc.cols)
			}
			if tc.rows != nil && !reflect.DeepEqual(resp.Rows, tc.rows) {
				t.Errorf("rows = %+v, want %+v", resp.Rows, tc.rows)
			}
		})
	}
}

func TestBaseQueryUsesLinksAndNoteCandidatesOnly(t *testing.T) {
	s := basesService(t, map[string]string{
		"garden/links.base": "views:\n  - type: list\n    name: Linked\n    filters: file.hasLink(\"garden/shelf/b.md\")\n  - type: list\n    name: Everything\n    order: [file.path, file.ext]\n",
	})
	resp, err := s.BaseQuery(asCaller("alice"), api.BaseQueryRequest{Path: "garden/links.base", View: "Linked"})
	if err != nil || len(resp.Rows) != 1 || resp.Rows[0].Path != "garden/shelf/a.md" {
		t.Fatalf("linked = %+v, %v", resp, err)
	}
	all, err := s.BaseQuery(asCaller("alice"), api.BaseQueryRequest{Path: "garden/links.base", View: "Everything"})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range all.Rows {
		paths = append(paths, r.Path)
	}
	// Only markdown notes are candidates; attachments and .base files never are.
	found := false
	for _, p := range paths {
		if !strings.HasSuffix(p, ".md") {
			t.Errorf("non-note candidate %q: %v", p, paths)
		}
		found = found || p == "garden/shelf/a.md"
	}
	if !found {
		t.Errorf("candidates lack garden/shelf/a.md: %v", paths)
	}
	if all.Columns[0] != "file path" || all.Columns[1] != "file extension" {
		t.Errorf("columns = %v", all.Columns)
	}
}

func TestBaseErrorsUseTheDocumentedCodes(t *testing.T) {
	s := basesService(t, map[string]string{
		"garden/bad-expr.base": "views:\n  - type: table\n    name: V\n    filters: 'file.unknownThing(1)'\n",
		"garden/bad-yaml.base": "views: [\n",
	})
	ctx := asCaller("alice")
	tests := []struct {
		name string
		req  api.BaseQueryRequest
		code api.ErrorCode
		msg  string
	}{
		{"not a base file", api.BaseQueryRequest{Path: "garden/notes.txt"}, api.CodeBadRequest, ".base"},
		{"a note", api.BaseQueryRequest{Path: "garden/shelf/a.md"}, api.CodeBadRequest, ".base"},
		{"empty path", api.BaseQueryRequest{}, api.CodeBadRequest, "path"},
		{"traversal", api.BaseQueryRequest{Path: "../x.base"}, api.CodeBadRequest, ""},
		{"missing base", api.BaseQueryRequest{Path: "garden/none.base"}, api.CodeNotFound, "none.base"},
		{"unknown view", api.BaseQueryRequest{Path: "garden/shelf.base", View: "Nope"}, api.CodeNotFound, "Nope"},
		{"no views", api.BaseQueryRequest{Path: "garden/other.base"}, api.CodeNotFound, "no views"},
		{"unsupported expression", api.BaseQueryRequest{Path: "garden/bad-expr.base"}, api.CodeBadRequest, "file.unknownThing(1)"},
		{"invalid yaml", api.BaseQueryRequest{Path: "garden/bad-yaml.base"}, api.CodeBadRequest, "YAML"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.BaseQuery(ctx, tc.req)
			wantCode(t, err, tc.code)
			if !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("error %q lacks %q", err, tc.msg)
			}
		})
	}
	_, err := s.BaseViews(ctx, api.BaseViewsRequest{Path: "garden/notes.txt"})
	wantCode(t, err, api.CodeBadRequest)
	_, err = s.BaseViews(ctx, api.BaseViewsRequest{Path: "garden/bad-yaml.base"})
	wantCode(t, err, api.CodeBadRequest)
}

func TestBaseMethodsRequireCallerAndSnapshot(t *testing.T) {
	calls := map[string]func(s *Service, ctx context.Context) error{
		"Bases": func(s *Service, ctx context.Context) error { _, err := s.Bases(ctx, api.BasesRequest{}); return err },
		"BaseViews": func(s *Service, ctx context.Context) error {
			_, err := s.BaseViews(ctx, api.BaseViewsRequest{Path: "a.base"})
			return err
		},
		"BaseQuery": func(s *Service, ctx context.Context) error {
			_, err := s.BaseQuery(ctx, api.BaseQueryRequest{Path: "a.base"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name+" without caller", func(t *testing.T) {
			wantCode(t, call(newFixture(t, nil).svc, context.Background()), api.CodeUnauthorized)
		})
		t.Run(name+" without snapshot", func(t *testing.T) {
			f := newFixture(t, nil)
			f.ix.snap = nil
			wantCode(t, call(f.svc, asCaller("alice")), api.CodeNotReady)
		})
	}
}

func TestBaseQueryRendersFileTagsInlineFirstAndNullsForMissing(t *testing.T) {
	s := basesService(t, map[string]string{
		"probe/probe.base": "views:\n  - type: table\n    name: V\n    filters: file.hasTag(\"game\")\n    order: [file.name, file.size, file.tags, tags, due, flag, list, missing]\n",
	})
	resp, err := s.BaseQuery(asCaller("alice"), api.BaseQueryRequest{Path: "probe/probe.base"})
	if err != nil {
		t.Fatal(err)
	}
	want := []api.BaseRow{{Path: "probe/d.md", Values: map[string]any{
		"file name": "d", "file size": "106", "file tags": "#inline, #game, #game/board", "tags": "#game, #game/board",
		"due": "2026-12-24", "flag": "true", "list": "x, y", "missing": nil}}}
	want[0].Values["file size"] = itoa(len(probeD))
	if !reflect.DeepEqual(resp.Rows, want) {
		t.Fatalf("rows = %+v\nwant   %+v", resp.Rows, want)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
