package service

import (
	"context"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// sampleService serves the sample vault through a real index.
func sampleService(t *testing.T, maxRead int) *Service {
	t.Helper()
	root := "../../testdata/vault"
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	ix := index.New(root, zs)
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(d *Deps) {
		d.Index, d.Spaces, d.Root, d.MaxReadBytes = ix, zs, root, maxRead
	}).svc
}

func TestReadResolvesPathsAndLinks(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	tests := []struct {
		name string
		req  api.ReadRequest
		path string
		code api.ErrorCode
	}{
		{"exact path", api.ReadRequest{Paths: []string{"codex-mem/topic/soil.md"}}, "codex-mem/topic/soil.md", ""},
		{"path in other case", api.ReadRequest{Paths: []string{"Codex-Mem/Topic/Soil.md"}}, "codex-mem/topic/soil.md", ""},
		{"wikilink", api.ReadRequest{Paths: []string{"[[topic/soil]]"}}, "codex-mem/topic/soil.md", ""},
		{"bare link text", api.ReadRequest{Paths: []string{"soil"}}, "codex-mem/topic/soil.md", ""},
		{"link with fragment and alias", api.ReadRequest{Paths: []string{"[[soil#Basics|x]]"}}, "codex-mem/topic/soil.md", ""},
		{"missing", api.ReadRequest{Paths: []string{"[[no such note]]"}}, "", api.CodeNotFound},
		{"missing path", api.ReadRequest{Paths: []string{"codex-mem/none.md"}}, "", api.CodeNotFound},
		{"hidden path", api.ReadRequest{Paths: []string{".obsidian/hidden-note.md"}}, "", api.CodeForbidden},
		{"traversal", api.ReadRequest{Paths: []string{"../secret.md"}}, "", api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.Read(ctx, tc.req)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || len(resp.Results) != 1 || resp.Results[0].Path != tc.path {
				t.Fatalf("got %+v, %v; want %s", resp, err, tc.path)
			}
			r := resp.Results[0]
			if r.Space != "codex-mem" || r.SHA256 == "" || r.Content == "" || r.TotalLines == 0 || r.StartLine != 1 || r.EndLine != r.TotalLines {
				t.Errorf("incomplete result: %+v", r.NoteMeta)
			}
		})
	}
}

func TestReadRelativeLinkUsesFrom(t *testing.T) {
	s := sampleService(t, 0)
	resp, err := s.Read(asCaller("alice"), api.ReadRequest{Paths: []string{"[[#Watering schedule]]"}, From: "codex-mem/topic/watering.md"})
	if err != nil || resp.Results[0].Path != "codex-mem/topic/watering.md" {
		t.Fatalf("got %+v, %v", resp, err)
	}
	_, err = s.Read(asCaller("alice"), api.ReadRequest{Paths: []string{"[[#Watering schedule]]"}})
	wantCode(t, err, api.CodeBadRequest)
}

func TestReadLinesHeadingAndTruncation(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	full, err := s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}})
	if err != nil {
		t.Fatal(err)
	}
	total := full.Results[0].TotalLines

	resp, err := s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}, Lines: "6-8"})
	if err != nil {
		t.Fatal(err)
	}
	r := resp.Results[0]
	if r.StartLine != 6 || r.EndLine != 8 || r.TotalLines != total || strings.Count(r.Content, "\n") != 3 {
		t.Errorf("lines 6-8: %d-%d of %d, content %q", r.StartLine, r.EndLine, r.TotalLines, r.Content)
	}
	resp, _ = s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}, Lines: "6-99999"})
	if resp.Results[0].EndLine != total {
		t.Errorf("open end not clamped: %d", resp.Results[0].EndLine)
	}
	_, err = s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}, Lines: "99999-"})
	wantCode(t, err, api.CodeBadRequest)

	resp, err = s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}, Heading: "Watering schedule"})
	if err != nil || !strings.HasPrefix(resp.Results[0].Content, "## Watering schedule") {
		t.Fatalf("heading read: %+v, %v", resp, err)
	}
	_, err = s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}, Heading: "Nope"})
	wantCode(t, err, api.CodeNotFound)

	small := sampleService(t, 60)
	resp, err = small.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md"}})
	if err != nil {
		t.Fatal(err)
	}
	r = resp.Results[0]
	if !r.Truncated || len(r.Content) > 60 || !strings.HasSuffix(r.Content, "\n") || r.EndLine >= r.TotalLines {
		t.Errorf("truncation: %+v", r)
	}
}

func TestReadFillsFrontmatterOutlinksAndUntrustedNotice(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	resp, err := s.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/watering.md", "inbox/clip-injection.md"}})
	if err != nil {
		t.Fatal(err)
	}
	trusted, untrusted := resp.Results[0], resp.Results[1]
	if trusted.Frontmatter["kind"] != "topic" || len(trusted.Outlinks) == 0 || trusted.Notice != "" || trusted.Untrusted {
		t.Errorf("trusted note: %+v", trusted)
	}
	for _, l := range trusted.Outlinks {
		if l.LineText == "" {
			t.Errorf("outlink without line text: %+v", l)
		}
	}
	if !untrusted.Untrusted || untrusted.Notice != api.UntrustedNotice {
		t.Errorf("untrusted note not labelled: %+v", untrusted.NoteMeta)
	}
}

func TestReadNonNoteFiles(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	resp, err := s.Read(ctx, api.ReadRequest{Paths: []string{"boards/garden-board.canvas"}})
	if err != nil || resp.Results[0].IsNote || resp.Results[0].Content == "" {
		t.Fatalf("canvas: %+v, %v", resp, err)
	}
	_, err = s.Read(ctx, api.ReadRequest{Paths: []string{"img/leaf.png"}})
	wantCode(t, err, api.CodeBadRequest)
	_, err = s.Read(ctx, api.ReadRequest{Paths: []string{"boards/garden-board.canvas"}, Heading: "x"})
	wantCode(t, err, api.CodeBadRequest)
}

func TestBacklinksOutlinksAndResolve(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	bl, err := s.Backlinks(ctx, api.LinksRequest{Path: "[[soil]]"})
	if err != nil || bl.Path != "codex-mem/topic/soil.md" || len(bl.Links) == 0 {
		t.Fatalf("backlinks: %+v, %v", bl, err)
	}
	for _, l := range bl.Links {
		if l.Source == "" || l.Line == 0 || !strings.Contains(l.LineText, "[[") {
			t.Errorf("backlink lacks source line: %+v", l)
		}
	}
	ol, err := s.Outlinks(ctx, api.LinksRequest{Path: "Garden Overview.md"})
	if err != nil || len(ol.Links) == 0 {
		t.Fatalf("outlinks: %+v, %v", ol, err)
	}
	unresolved := 0
	for _, l := range ol.Links {
		if l.Resolution == api.UnresolvedKind {
			unresolved++
		}
	}
	if unresolved == 0 {
		t.Error("expected the sample's broken link to show as unresolved")
	}

	for _, link := range []string{"soil", "[[soil]]", "[[topic/soil#x|y]]"} {
		r, err := s.Resolve(ctx, api.ResolveRequest{Link: link})
		if err != nil || r.Resolution != api.ResolvedKind || r.Resolved != "codex-mem/topic/soil.md" {
			t.Errorf("resolve %q = %+v, %v", link, r, err)
		}
	}
	r, _ := s.Resolve(ctx, api.ResolveRequest{Link: "[[Planting Calendar]]"})
	if r.Resolution != api.UnresolvedKind {
		t.Errorf("missing link = %+v", r)
	}
	r, err = s.Resolve(ctx, api.ResolveRequest{Link: "[[#Beds]]", From: "Garden Overview.md"})
	if err != nil || r.Resolution != api.SelfKind || r.Resolved != "Garden Overview.md" {
		t.Errorf("self link = %+v, %v", r, err)
	}
}

func TestQueriesLabelUntrustedAndFilterSpaces(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	def, err := s.Search(ctx, api.SearchRequest{Query: "tomato"})
	if err != nil || len(def.Hits) == 0 {
		t.Fatalf("search: %+v, %v", def, err)
	}
	for _, h := range def.Hits {
		if h.Space == "inbox" {
			t.Errorf("untrusted space searched by default: %s", h.Path)
		}
	}
	inbox, err := s.Search(ctx, api.SearchRequest{Query: "tomato", Spaces: []string{"inbox"}})
	if err != nil || len(inbox.Hits) == 0 {
		t.Fatalf("inbox search: %+v, %v", inbox, err)
	}
	for _, h := range inbox.Hits {
		if !h.Untrusted {
			t.Errorf("inbox hit not labelled: %s", h.Path)
		}
	}
	all, err := s.Ls(ctx, api.LsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	spaces := map[string]bool{}
	for _, e := range all.Entries {
		spaces[e.Space] = true
		if e.Untrusted != (e.Space == "inbox") {
			t.Errorf("ls entry %s untrusted=%v", e.Path, e.Untrusted)
		}
	}
	if !spaces["inbox"] || !spaces["generated"] {
		t.Errorf("ls without spaces must cover every space, got %v", spaces)
	}
	g, err := s.Grep(ctx, api.GrepRequest{Pattern: "watering", IgnoreCase: true, Context: 1})
	if err != nil || len(g.Matches) == 0 {
		t.Errorf("grep: %+v, %v", g, err)
	}
	if _, err := s.Tags(ctx, api.TagsRequest{}); err != nil {
		t.Error(err)
	}
	if _, err := s.Lint(ctx, api.LintRequest{}); err != nil {
		t.Error(err)
	}
}
