package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// obsidianService serves a small temporary vault through a real index.
func obsidianService(t *testing.T, files map[string]string) *Service {
	t.Helper()
	root := t.TempDir()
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

var probeVault = map[string]string{
	"probe4/zebra-name.md": "nothing relevant here",
	"probe4/body-only.md":  "the zebra is in the body\nsecond line has Apple",
	"probe4/tagged.md":     "---\ntags: [fruit/apple]\nstatus: done\nprice: 5\n---\n# Intro\nplain words\n## Tasks\n- [ ] buy milk\n- [x] buy bread\n\npara one line\npara one line two red\n\nother para blue",
	"probe4/case.md":       "Red apple and GREEN pear",
	"probe4/inline.md":     "text #fruit inline\nred and blue on one line",
	"probe4/notes.txt":     "zebra in a text file",
}

func TestSearchObsidianProbeQueries(t *testing.T) {
	s := obsidianService(t, probeVault)
	ctx := asCaller("alice")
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
		{`line:(red blue)`, []string{"inline"}},
		{`block:(red blue)`, []string{"inline"}},
		{`section:(milk bread)`, []string{"tagged"}},
		{`task:milk`, []string{"tagged"}},
		{`task-todo:bread`, nil},
		{`task-done:bread`, []string{"tagged"}},
		{`[status]`, []string{"tagged"}},
		{`[status:done]`, []string{"tagged"}},
		{`[price:5]`, []string{"tagged"}},
		{`/gr[e]+n/`, []string{"case"}},
		{`match-case:Red`, []string{"case"}},
		{`match-case:red`, []string{"inline", "tagged"}},
		{`apple pear`, []string{"case"}},
		{`(red OR zebra) -pear`, []string{"body-only", "inline", "tagged", "zebra-name"}},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			resp, err := s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: tc.query})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, h := range resp.Hits {
				got = append(got, strings.TrimSuffix(filepath.Base(h.Path), ".md"))
				if h.Score != 0 || h.MatchedTerms != 0 {
					t.Errorf("hit %s is ranked: score %v terms %d", h.Path, h.Score, h.MatchedTerms)
				}
			}
			if !slices.Equal(got, tc.want) || resp.Total != len(tc.want) {
				t.Errorf("hits = %v (total %d), want %v", got, resp.Total, tc.want)
			}
			if !slices.IsSorted(got) {
				t.Errorf("hits not sorted by path: %v", got)
			}
		})
	}
}

func TestSearchObsidianLimitFiltersAndSnippet(t *testing.T) {
	s := obsidianService(t, probeVault)
	ctx := asCaller("alice")

	resp, err := s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: "path:probe4", Limit: 2})
	if err != nil || len(resp.Hits) != 2 || resp.Total != 5 {
		t.Fatalf("limit: hits %d total %d err %v, want 2 hits of 5", len(resp.Hits), resp.Total, err)
	}
	if resp.Hits[0].Path != "probe4/body-only.md" || !resp.Hits[0].IsNote || resp.Hits[0].Title != "body-only" {
		t.Errorf("first hit meta = %+v", resp.Hits[0].NoteMeta)
	}

	resp, err = s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: "path:probe4", Tags: []string{"fruit/apple"}})
	if err != nil || len(resp.Hits) != 1 || resp.Hits[0].Path != "probe4/tagged.md" {
		t.Errorf("tag filter: %+v, %v", resp, err)
	}
	resp, err = s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: "path:probe4", Where: map[string]string{"status": "done"}})
	if err != nil || len(resp.Hits) != 1 || resp.Hits[0].Path != "probe4/tagged.md" {
		t.Errorf("where filter: %+v, %v", resp, err)
	}
	resp, err = s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: "path:probe4", Spaces: []string{"inbox"}})
	if err != nil || len(resp.Hits) != 0 || resp.Hits == nil {
		t.Errorf("space filter: %+v, %v", resp, err)
	}

	resp, err = s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: "apple"})
	if err != nil || len(resp.Hits) < 1 {
		t.Fatalf("snippet search: %+v, %v", resp, err)
	}
	if got := resp.Hits[0].Snippet; got != "second line has Apple" {
		t.Errorf("snippet = %q, want the first matching line", got)
	}
}

func TestSearchObsidianRejectsBadQueries(t *testing.T) {
	s := obsidianService(t, probeVault)
	ctx := asCaller("alice")
	for _, q := range []string{`(a b`, `a)`, `"abc`, `file:`, `/(?=x)/`, `/[/`, `a OR`, `[`} {
		t.Run(q, func(t *testing.T) {
			_, err := s.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: q})
			wantCode(t, err, api.CodeBadRequest)
			if err != nil && !strings.Contains(err.Error(), "position") {
				t.Errorf("error %q does not name a position", err)
			}
		})
	}
	// The same text is an ordinary keyword query in keyword mode.
	if _, err := s.Search(ctx, api.SearchRequest{Query: `(a b`}); err != nil {
		t.Errorf("keyword mode rejected %q: %v", `(a b`, err)
	}
}
