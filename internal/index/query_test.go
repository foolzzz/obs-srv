package index

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func makeTestSnapshot(files []*File, notes []*Note, out map[string][]ResolvedLink) *Snapshot {
	s := &Snapshot{
		Files: make(map[string]*File, len(files)+len(notes)),
		Notes: make(map[string]*Note, len(notes)),
		Out:   out,
		In:    make(map[string][]ResolvedLink),
		Lower: make(map[string]string, len(files)+len(notes)),
	}
	for _, f := range files {
		cp := *f
		s.Files[cp.Path] = &cp
		s.Lower[strings.ToLower(cp.Path)] = cp.Path
	}
	for _, n := range notes {
		cp := *n
		if cp.Lower == "" && cp.Content != "" {
			cp.Lower = strings.ToLower(cp.Content)
		}
		s.Notes[cp.Path] = &cp
		f := cp.File
		s.Files[cp.Path] = &f
		s.Lower[strings.ToLower(cp.Path)] = cp.Path
	}
	return s
}

func TestSearchRankingAndFilters(t *testing.T) {
	notes := []*Note{
		{
			File: File{Path: "cooking/tomato-soup.md", Space: "recipes", SHA256: "h1", Size: 120},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "recipe",
					"summary": "Warm roasted tomato soup with basil",
					"season":  "autumn",
					"steps":   []any{"roast", "blend", "simmer"},
				},
				Aliases: []string{"Red Soup"},
				Tags:    []string{"Soup", "Comfort"},
			},
			Title:   "tomato-soup",
			Content: "Roast ripe tomatoes and garlic, then simmer with fresh basil.",
		},
		{
			File: File{Path: "garden/tomato-care.md", Space: "garden", SHA256: "h2", Size: 140},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "guide",
					"summary": "Prune tomato vines weekly",
					"season":  "summer",
					"steps":   []string{"water", "prune"},
				},
				Aliases: []string{"Tomato Growing"},
				Tags:    []string{"garden", "summer"},
			},
			Title:   "tomato-care",
			Content: "Water deeply and support tomato stems as they grow. Tomato plants love sun.",
		},
		{
			File: File{Path: "garden/basil-notes.md", Space: "garden", SHA256: "h3", Size: 90},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "guide",
					"summary": "Companion herb for tomato beds",
					"season":  "summer",
				},
				Tags: []string{"garden", "herbs"},
			},
			Title:   "basil-notes",
			Content: "Basil pairs well with tomato and keeps pests away.",
		},
		{
			File: File{Path: "travel/kyoto-tea.md", Space: "travel", SHA256: "h4", Size: 110},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "journal",
					"summary": "京都抹茶与清晨漫步",
					"rating":  5,
				},
				Aliases: []string{"京都旅行"},
				Tags:    []string{"Travel", "京都"},
			},
			Title:   "kyoto-tea",
			Content: "清晨在京都宇治喝一杯温热的抹茶，沿河散步看红叶。",
		},
		{
			File: File{Path: "garden/tie-a.md", Space: "garden", SHA256: "h5", Size: 50},
			Parsed: ofm.Parsed{
				Tags: []string{"tie"},
			},
			Title:   "tie-a",
			Content: "compost bin checklist",
		},
		{
			File: File{Path: "garden/tie-b.md", Space: "garden", SHA256: "h6", Size: 50},
			Parsed: ofm.Parsed{
				Tags: []string{"tie"},
			},
			Title:   "tie-b",
			Content: "compost bin checklist",
		},
	}
	s := makeTestSnapshot(nil, notes, nil)

	tests := []struct {
		name      string
		req       api.SearchRequest
		spaces    map[string]bool
		wantPaths []string
		wantTotal int
	}{
		{
			name:      "empty query returns empty hits",
			req:       api.SearchRequest{Query: "   \t\n "},
			wantPaths: []string{},
			wantTotal: 0,
		},
		{
			name:      "multi-term matched_terms beats single-term higher score",
			req:       api.SearchRequest{Query: "tomato basil"},
			wantPaths: []string{"cooking/tomato-soup.md", "garden/basil-notes.md", "garden/tomato-care.md"},
			wantTotal: 3,
		},
		{
			name:      "tie-break by path asc when matched_terms and score equal",
			req:       api.SearchRequest{Query: "compost"},
			wantPaths: []string{"garden/tie-a.md", "garden/tie-b.md"},
			wantTotal: 2,
		},
		{
			name:      "space filter limits candidates",
			req:       api.SearchRequest{Query: "tomato"},
			spaces:    map[string]bool{"garden": true},
			wantPaths: []string{"garden/tomato-care.md", "garden/basil-notes.md"},
			wantTotal: 2,
		},
		{
			name:      "empty non-nil space set matches nothing",
			req:       api.SearchRequest{Query: "tomato"},
			spaces:    map[string]bool{},
			wantPaths: []string{},
			wantTotal: 0,
		},
		{
			name:      "tags filter requires all tags case-insensitively",
			req:       api.SearchRequest{Query: "tomato", Tags: []string{"GARDEN", "Herbs"}},
			wantPaths: []string{"garden/basil-notes.md"},
			wantTotal: 1,
		},
		{
			name:      "where filter matches scalar string and int via fmt.Sprint",
			req:       api.SearchRequest{Query: "抹茶", Where: map[string]string{"rating": "5"}},
			wantPaths: []string{"travel/kyoto-tea.md"},
			wantTotal: 1,
		},
		{
			name:      "where filter matches list element in []any",
			req:       api.SearchRequest{Query: "tomato", Where: map[string]string{"steps": "simmer"}},
			wantPaths: []string{"cooking/tomato-soup.md"},
			wantTotal: 1,
		},
		{
			name:      "where filter matches list element in []string",
			req:       api.SearchRequest{Query: "tomato", Where: map[string]string{"steps": "prune"}},
			wantPaths: []string{"garden/tomato-care.md"},
			wantTotal: 1,
		},
		{
			name:      "chinese terms match aliases, tags, summary, and body",
			req:       api.SearchRequest{Query: "京都 红叶"},
			wantPaths: []string{"travel/kyoto-tea.md"},
			wantTotal: 1,
		},
		{
			name:      "limit truncates hits while preserving total",
			req:       api.SearchRequest{Query: "tomato", Limit: 1},
			wantPaths: []string{"garden/tomato-care.md"},
			wantTotal: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Search(tc.req, tc.spaces)
			if got.Hits == nil {
				t.Fatalf("Hits is nil, want non-nil slice")
			}
			if got.Total != tc.wantTotal {
				t.Fatalf("Total = %d, want %d", got.Total, tc.wantTotal)
			}
			gotPaths := make([]string, len(got.Hits))
			for i, h := range got.Hits {
				gotPaths[i] = h.Path
			}
			if !slices.Equal(gotPaths, tc.wantPaths) {
				t.Fatalf("paths = %v, want %v", gotPaths, tc.wantPaths)
			}
		})
	}

	for _, snap := range []*Snapshot{nil, {}} {
		got := snap.Search(api.SearchRequest{Query: "tomato"}, nil)
		if got.Hits == nil || len(got.Hits) != 0 || got.Total != 0 {
			t.Fatalf("empty snapshot Search = %+v, want non-nil empty Hits and Total 0", got)
		}
	}
}

func TestSearchExactWeightCalculation(t *testing.T) {
	// "saffron":
	// path: "cooking/saffron.md" -> 1 * 5 = 5
	// title: "saffron"           -> 1 * 5 = 5
	// aliases: ["saffron rice"]  -> 1 * 3 = 3
	// tags: ["saffron"]          -> 1 * 3 = 3
	// summary: "saffron notes"   -> 1 * 3 = 3
	// body: "saffron saffron"    -> 2 * 1 = 2
	// total = 21
	s := makeTestSnapshot(nil, []*Note{
		{
			File: File{Path: "cooking/saffron.md", Space: "recipes"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"summary": "saffron notes"},
				Aliases:     []string{"saffron rice"},
				Tags:        []string{"saffron"},
			},
			Title:   "saffron",
			Content: "Add Saffron and more saffron to the broth.",
		},
	}, nil)

	resp := s.Search(api.SearchRequest{Query: "SAFFRON"}, nil)
	if len(resp.Hits) != 1 {
		t.Fatalf("len(Hits) = %d, want 1", len(resp.Hits))
	}
	if resp.Hits[0].Score != 21 {
		t.Fatalf("Score = %v, want 21", resp.Hits[0].Score)
	}
	if resp.Hits[0].MatchedTerms != 1 {
		t.Fatalf("MatchedTerms = %d, want 1", resp.Hits[0].MatchedTerms)
	}
}

func TestSearchLimitClamping(t *testing.T) {
	notes := make([]*Note, 250)
	for i := range notes {
		p := fmt.Sprintf("garden/note-%03d.md", i)
		notes[i] = &Note{
			File:    File{Path: p, Space: "garden"},
			Title:   fmt.Sprintf("note-%03d", i),
			Content: "seedling watering log",
		}
	}
	s := makeTestSnapshot(nil, notes, nil)

	for _, tc := range []struct {
		name    string
		limit   int
		wantLen int
	}{
		{name: "zero defaults to 10", limit: 0, wantLen: 10},
		{name: "negative defaults to 10", limit: -5, wantLen: 10},
		{name: "explicit within range", limit: 5, wantLen: 5},
		{name: "within the max", limit: 100, wantLen: 100},
		{name: "above 200 clamps to 200", limit: 1000, wantLen: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Search(api.SearchRequest{Query: "seedling", Limit: tc.limit}, nil)
			if got.Total != 250 {
				t.Fatalf("Total = %d, want 250", got.Total)
			}
			if len(got.Hits) != tc.wantLen {
				t.Fatalf("len(Hits) = %d, want %d", len(got.Hits), tc.wantLen)
			}
		})
	}
}

func TestSearchSnippets(t *testing.T) {
	longPrefix := strings.Repeat("a", 100)
	longSuffix := strings.Repeat("z", 100)
	zhPrefix := strings.Repeat("春", 95)
	zhSuffix := strings.Repeat("秋", 95)

	tests := []struct {
		name       string
		content    string
		query      string
		wantSubstr string
		wantPrefix bool
		wantSuffix bool
	}{
		{
			name:       "short content preserves case and flattens newlines without ellipsis",
			content:    "First line\nMixedCase Target\r\nThird line",
			query:      "target",
			wantSubstr: "First line MixedCase Target Third line",
			wantPrefix: false,
			wantSuffix: false,
		},
		{
			name:       "long ascii content adds ellipsis on both sides",
			content:    longPrefix + " Rosemary " + longSuffix,
			query:      "rosemary",
			wantSubstr: " Rosemary ",
			wantPrefix: true,
			wantSuffix: true,
		},
		{
			name:       "multibyte chinese content is rune-safe",
			content:    zhPrefix + "桂花乌龙茶" + zhSuffix,
			query:      "乌龙茶",
			wantSubstr: "桂花乌龙茶",
			wantPrefix: true,
			wantSuffix: true,
		},
		{
			name:       "lowercase shrinking byte length (İ -> i) preserves exact slice",
			content:    "İstanbul " + strings.Repeat("b", 90) + " CardamomTea " + strings.Repeat("c", 90),
			query:      "cardamomtea",
			wantSubstr: " CardamomTea ",
			wantPrefix: true,
			wantSuffix: true,
		},
		{
			name:       "matching directly on İ preserves original uppercase İ",
			content:    "Trip to İstanbul Markets in Spring",
			query:      "istanbul",
			wantSubstr: "İstanbul",
			wantPrefix: false,
			wantSuffix: false,
		},
		{
			name:       "cancelling byte length changes (İ shrink + Ⱥ grow) still slices accurately",
			content:    "İstanbul " + strings.Repeat("x", 90) + " SaffronCake " + strings.Repeat("y", 90) + " Ⱥ",
			query:      "saffroncake",
			wantSubstr: " SaffronCake ",
			wantPrefix: true,
			wantSuffix: true,
		},
		{
			name:       "title-only match falls back to start of body",
			content:    "Line one\nLine two",
			query:      "mint-tea",
			wantSubstr: "Line one Line two",
			wantPrefix: false,
			wantSuffix: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := makeTestSnapshot(nil, []*Note{
				{
					File:    File{Path: "notes/mint-tea.md", Space: "recipes"},
					Title:   "mint-tea",
					Content: tc.content,
				},
			}, nil)
			resp := s.Search(api.SearchRequest{Query: tc.query}, nil)
			if len(resp.Hits) != 1 {
				t.Fatalf("len(Hits) = %d, want 1", len(resp.Hits))
			}
			snip := resp.Hits[0].Snippet
			if !utf8.ValidString(snip) {
				t.Fatalf("snippet is invalid UTF-8: %q", snip)
			}
			if strings.ContainsAny(snip, "\r\n") {
				t.Fatalf("snippet contains newline: %q", snip)
			}
			if !strings.Contains(snip, tc.wantSubstr) {
				t.Fatalf("snippet %q does not contain %q", snip, tc.wantSubstr)
			}
			if got := strings.HasPrefix(snip, "…"); got != tc.wantPrefix {
				t.Fatalf("HasPrefix(…) = %v, want %v (snippet=%q)", got, tc.wantPrefix, snip)
			}
			if got := strings.HasSuffix(snip, "…"); got != tc.wantSuffix {
				t.Fatalf("HasSuffix(…) = %v, want %v (snippet=%q)", got, tc.wantSuffix, snip)
			}
		})
	}
}

func TestGrep(t *testing.T) {
	s := makeTestSnapshot(nil, []*Note{
		{
			File:    File{Path: "garden/b.md", Space: "garden"},
			Title:   "b",
			Content: "line1\nMint leaf\nline3\nMINT tea\nline5\n",
		},
		{
			File:    File{Path: "garden/sub/a.md", Space: "garden"},
			Title:   "a",
			Content: "alpha\r\nbeta mint\r\ngamma\r\n",
		},
		{
			File:    File{Path: "travel/c.md", Space: "travel"},
			Title:   "c",
			Content: "mint in Marrakech\n",
		},
	}, nil)

	t.Run("case-sensitive with context and sorted order", func(t *testing.T) {
		resp, err := s.Grep(api.GrepRequest{Pattern: "mint", Context: 1}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Truncated {
			t.Fatalf("Truncated = true, want false")
		}
		if len(resp.Matches) != 2 {
			t.Fatalf("len(Matches) = %d, want 2: %+v", len(resp.Matches), resp.Matches)
		}
		if resp.Matches[0].Path != "garden/sub/a.md" || resp.Matches[0].Line != 2 || resp.Matches[0].Text != "beta mint" {
			t.Fatalf("match[0] = %+v", resp.Matches[0])
		}
		if !slices.Equal(resp.Matches[0].Before, []string{"alpha"}) || !slices.Equal(resp.Matches[0].After, []string{"gamma"}) {
			t.Fatalf("match[0] context = before:%v after:%v", resp.Matches[0].Before, resp.Matches[0].After)
		}
		if resp.Matches[1].Path != "travel/c.md" || resp.Matches[1].Line != 1 {
			t.Fatalf("match[1] = %+v", resp.Matches[1])
		}
		if len(resp.Matches[1].Before) != 0 || len(resp.Matches[1].After) != 0 {
			t.Fatalf("match[1] expected no context, got before:%v after:%v", resp.Matches[1].Before, resp.Matches[1].After)
		}
	})

	t.Run("ignore case, path glob, space filter", func(t *testing.T) {
		resp, err := s.Grep(api.GrepRequest{
			Pattern:    "mint",
			IgnoreCase: true,
			PathGlob:   "garden/**/*.md",
		}, map[string]bool{"garden": true})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.Matches) != 3 {
			t.Fatalf("len(Matches) = %d, want 3: %+v", len(resp.Matches), resp.Matches)
		}
		if resp.Matches[0].Path != "garden/b.md" || resp.Matches[0].Line != 2 ||
			resp.Matches[1].Path != "garden/b.md" || resp.Matches[1].Line != 4 ||
			resp.Matches[2].Path != "garden/sub/a.md" || resp.Matches[2].Line != 2 {
			t.Fatalf("unexpected order: %+v", resp.Matches)
		}
	})

	t.Run("limit exact vs truncated", func(t *testing.T) {
		resp, err := s.Grep(api.GrepRequest{Pattern: "mint", IgnoreCase: true, Limit: 4}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Truncated || len(resp.Matches) != 4 {
			t.Fatalf("exact limit: len=%d truncated=%v, want 4/false", len(resp.Matches), resp.Truncated)
		}

		resp, err = s.Grep(api.GrepRequest{Pattern: "mint", IgnoreCase: true, Limit: 2}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resp.Truncated || len(resp.Matches) != 2 {
			t.Fatalf("truncated limit: len=%d truncated=%v, want 2/true", len(resp.Matches), resp.Truncated)
		}
	})

	t.Run("context clamped to 0..10", func(t *testing.T) {
		lines := make([]string, 30)
		for i := range lines {
			lines[i] = fmt.Sprintf("row-%02d", i+1)
		}
		big := makeTestSnapshot(nil, []*Note{
			{File: File{Path: "big.md", Space: "garden"}, Content: strings.Join(lines, "\n")},
		}, nil)

		resp, err := big.Grep(api.GrepRequest{Pattern: "row-15", Context: 25}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.Matches) != 1 || len(resp.Matches[0].Before) != 10 || len(resp.Matches[0].After) != 10 {
			t.Fatalf("context clamp >10 failed: %+v", resp.Matches)
		}

		resp, err = big.Grep(api.GrepRequest{Pattern: "row-15", Context: -3}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.Matches[0].Before) != 0 || len(resp.Matches[0].After) != 0 {
			t.Fatalf("context clamp <0 failed: %+v", resp.Matches)
		}
	})

	t.Run("invalid pattern and invalid glob return bad_request", func(t *testing.T) {
		if _, err := s.Grep(api.GrepRequest{Pattern: "[unclosed"}, nil); !api.IsCode(err, api.CodeBadRequest) {
			t.Fatalf("invalid regex err = %v, want CodeBadRequest", err)
		}
		if _, err := s.Grep(api.GrepRequest{Pattern: "mint", PathGlob: "[unclosed"}, nil); !api.IsCode(err, api.CodeBadRequest) {
			t.Fatalf("invalid glob err = %v, want CodeBadRequest", err)
		}
		// Empty snapshot must still reject invalid glob.
		empty := &Snapshot{}
		if _, err := empty.Grep(api.GrepRequest{Pattern: "mint", PathGlob: "[unclosed"}, nil); !api.IsCode(err, api.CodeBadRequest) {
			t.Fatalf("empty snapshot invalid glob err = %v, want CodeBadRequest", err)
		}
	})

	t.Run("limit defaults to 200 and clamps at 2000", func(t *testing.T) {
		bigContent := strings.Repeat("match-line\n", 2050)
		big := makeTestSnapshot(nil, []*Note{
			{File: File{Path: "big.md", Space: "garden"}, Content: bigContent},
		}, nil)

		resp, err := big.Grep(api.GrepRequest{Pattern: "match-line"}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.Matches) != 200 || !resp.Truncated {
			t.Fatalf("default limit: len=%d truncated=%v, want 200/true", len(resp.Matches), resp.Truncated)
		}

		resp, err = big.Grep(api.GrepRequest{Pattern: "match-line", Limit: 5000}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.Matches) != 2000 || !resp.Truncated {
			t.Fatalf("max limit clamp: len=%d truncated=%v, want 2000/true", len(resp.Matches), resp.Truncated)
		}
	})

	t.Run("nil and empty snapshots return non-nil empty matches", func(t *testing.T) {
		for _, snap := range []*Snapshot{nil, {}} {
			resp, err := snap.Grep(api.GrepRequest{Pattern: "mint"}, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.Matches == nil || len(resp.Matches) != 0 || resp.Truncated {
				t.Fatalf("got %+v, want non-nil empty Matches", resp)
			}
		}
	})
}

func TestLs(t *testing.T) {
	mod := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	s := makeTestSnapshot(
		[]*File{
			{Path: "garden/photos/rose.png", Space: "garden", Size: 2048, ModTime: mod, SHA256: "img1"},
			{Path: "travel/map.pdf", Space: "travel", Size: 4096, ModTime: mod, SHA256: "pdf1"},
		},
		[]*Note{
			{
				File:   File{Path: "garden/roses.md", Space: "garden", Size: 100, ModTime: mod, SHA256: "md1"},
				Parsed: ofm.Parsed{Frontmatter: map[string]any{"kind": "guide", "summary": "Rose pruning"}},
				Title:  "roses",
			},
			{
				File:  File{Path: "garden/sub/soil.md", Space: "garden", Size: 80, ModTime: mod, SHA256: "md2"},
				Title: "soil",
			},
		},
		nil,
	)

	tests := []struct {
		name      string
		glob      string
		spaces    map[string]bool
		wantPaths []string
		wantErr   bool
	}{
		{
			name:      "empty glob lists all files sorted",
			glob:      "",
			wantPaths: []string{"garden/photos/rose.png", "garden/roses.md", "garden/sub/soil.md", "travel/map.pdf"},
		},
		{
			name:      "single star matches direct children only",
			glob:      "garden/*",
			wantPaths: []string{"garden/roses.md"},
		},
		{
			name:      "doublestar matches nested markdown files",
			glob:      "garden/**/*.md",
			wantPaths: []string{"garden/roses.md", "garden/sub/soil.md"},
		},
		{
			name:      "space filter excludes other spaces",
			glob:      "**/*",
			spaces:    map[string]bool{"travel": true},
			wantPaths: []string{"travel/map.pdf"},
		},
		{
			name:    "invalid glob returns bad_request",
			glob:    "garden/[bad",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.Ls(api.LsRequest{Glob: tc.glob}, tc.spaces)
			if tc.wantErr {
				if !api.IsCode(err, api.CodeBadRequest) {
					t.Fatalf("err = %v, want CodeBadRequest", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.Entries == nil {
				t.Fatalf("Entries is nil, want non-nil slice")
			}
			gotPaths := make([]string, len(resp.Entries))
			for i, e := range resp.Entries {
				gotPaths[i] = e.Path
			}
			if !slices.Equal(gotPaths, tc.wantPaths) {
				t.Fatalf("paths = %v, want %v", gotPaths, tc.wantPaths)
			}
		})
	}

	// Verify Meta fields on both attachment and note entries.
	resp, err := s.Ls(api.LsRequest{}, map[string]bool{"garden": true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Entries[0].IsNote || resp.Entries[0].Title != "rose.png" {
		t.Fatalf("attachment meta = %+v", resp.Entries[0])
	}
	if !resp.Entries[1].IsNote || resp.Entries[1].Title != "roses" || resp.Entries[1].Kind != "guide" || resp.Entries[1].Summary != "Rose pruning" {
		t.Fatalf("note meta = %+v", resp.Entries[1])
	}

	// Nil and empty snapshots return non-nil empty Entries.
	for _, snap := range []*Snapshot{nil, {}} {
		empty, err := snap.Ls(api.LsRequest{}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if empty.Entries == nil || len(empty.Entries) != 0 {
			t.Fatalf("empty Entries = %#v, want non-nil empty slice", empty.Entries)
		}
	}
}

func TestTags(t *testing.T) {
	s := makeTestSnapshot(nil, []*Note{
		{
			File:   File{Path: "cooking/pasta.md", Space: "recipes"},
			Parsed: ofm.Parsed{Tags: []string{"Italian", "dinner", "italian"}},
		},
		{
			File:   File{Path: "cooking/risotto.md", Space: "recipes"},
			Parsed: ofm.Parsed{Tags: []string{"italian", "rice"}},
		},
		{
			File:   File{Path: "garden/herbs.md", Space: "garden"},
			Parsed: ofm.Parsed{Tags: []string{"Dinner", "botany"}},
		},
	}, nil)

	resp := s.Tags(nil)
	want := []api.TagCount{
		{Tag: "Italian", Count: 2, Notes: []string{"cooking/pasta.md", "cooking/risotto.md"}},
		{Tag: "dinner", Count: 2, Notes: []string{"cooking/pasta.md", "garden/herbs.md"}},
		{Tag: "botany", Count: 1, Notes: []string{"garden/herbs.md"}},
		{Tag: "rice", Count: 1, Notes: []string{"cooking/risotto.md"}},
	}
	if len(resp.Tags) != len(want) {
		t.Fatalf("Tags = %+v, want %+v", resp.Tags, want)
	}
	for i := range want {
		if resp.Tags[i].Tag != want[i].Tag || resp.Tags[i].Count != want[i].Count || !slices.Equal(resp.Tags[i].Notes, want[i].Notes) {
			t.Fatalf("Tags[%d] = %+v, want %+v", i, resp.Tags[i], want[i])
		}
	}

	// Space filter changes both counts and first-seen display spelling.
	gardenResp := s.Tags(map[string]bool{"garden": true})
	if len(gardenResp.Tags) != 2 || gardenResp.Tags[0].Tag != "Dinner" || gardenResp.Tags[1].Tag != "botany" {
		t.Fatalf("garden tags = %+v", gardenResp.Tags)
	}

	// Nil and empty snapshots return non-nil empty slices.
	for _, snap := range []*Snapshot{nil, {}} {
		empty := snap.Tags(nil)
		if empty.Tags == nil || len(empty.Tags) != 0 {
			t.Fatalf("empty Tags = %#v, want non-nil empty slice", empty.Tags)
		}
	}
}

func TestLint(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	files := []*File{
		{Path: "generated/reports/weekly.md", Space: "generated"},
		{Path: "generated/digests/2026/nov.md", Space: "generated"},
		{Path: "generated/scratch/a.md", Space: "generated"},
		{Path: "generated/scratch/deep/b.md", Space: "generated"},
		{Path: "generated/charts/plot.png", Space: "generated"},
		{Path: "generated/loose.md", Space: "generated"},
	}
	notes := []*Note{
		{
			File: File{Path: "guides/alpha.md", Space: "guides"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "guide",
					"summary": "All required fields set",
					"tags":    []string{"ok"},
				},
			},
			Title:   "alpha",
			Content: "Line 1 ok\nSee [[missing-note]]\nAlso [[dup]]\nAnd [[valid]]\n",
		},
		{
			File: File{Path: "guides/beta.md", Space: "guides"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "",
					"summary": nil,
					"tags":    []any{},
					"count":   0,
				},
			},
			Title:   "beta",
			Content: "Broken [[nope]] here\n",
		},
		{
			File: File{Path: "inbox/old-date.md", Space: "inbox"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"imported_at": "2026-10-01"},
			},
			Title: "old-date",
		},
		{
			File: File{Path: "inbox/old-rfc3339.md", Space: "inbox"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"imported_at": "2026-10-20T09:00:00Z"},
			},
			Title: "old-rfc3339",
		},
		{
			File: File{Path: "inbox/old-yaml-time.md", Space: "inbox"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"imported_at": time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)},
			},
			Title: "old-yaml-time",
		},
		{
			File: File{Path: "inbox/fresh-boundary.md", Space: "inbox"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"imported_at": "2026-10-31"},
			},
			Title: "fresh-boundary",
		},
		{
			File: File{Path: "inbox/missing-date.md", Space: "inbox"},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{"kind": "clipping"},
			},
			Title: "missing-date",
		},
	}
	out := map[string][]ResolvedLink{
		"guides/alpha.md": {
			{
				Link:       ofm.Link{Line: 3, Raw: "[[dup]]", Target: "dup"},
				Source:     "guides/alpha.md",
				Resolution: Resolution{Kind: Ambiguous, Candidates: []string{"a/dup.md", "b/dup.md"}},
			},
			{
				Link:       ofm.Link{Line: 2, Raw: "[[missing-note]]", Target: "missing-note"},
				Source:     "guides/alpha.md",
				Resolution: Resolution{Kind: Unresolved},
			},
			{
				Link:       ofm.Link{Line: 4, Raw: "[[valid]]", Target: "valid"},
				Source:     "guides/alpha.md",
				Resolution: Resolution{Kind: Resolved, Path: "guides/valid.md"},
			},
		},
		"guides/beta.md": {
			{
				Link:       ofm.Link{Line: 1, Raw: "[[nope]]", Target: "nope"},
				Source:     "guides/beta.md",
				Resolution: Resolution{Kind: Unresolved},
			},
		},
	}

	s := makeTestSnapshot(files, notes, out)
	in := LintInput{
		RequiredFields: map[string][]string{
			"guides": {"kind", "summary", "tags", "count"},
		},
		StaleDays: map[string]int{
			"inbox": 30,
		},
		GeneratedSpace: "generated",
		Registered:     []string{"generated/reports", "Generated/Digests/"},
	}

	resp := s.Lint(in, nil, now)

	// Unresolved
	if len(resp.Unresolved) != 2 {
		t.Fatalf("Unresolved = %+v, want 2 items", resp.Unresolved)
	}
	if resp.Unresolved[0].Source != "guides/alpha.md" || resp.Unresolved[0].Line != 2 || resp.Unresolved[0].LineText != "See [[missing-note]]" || resp.Unresolved[0].Resolution != api.UnresolvedKind {
		t.Fatalf("Unresolved[0] = %+v", resp.Unresolved[0])
	}
	if resp.Unresolved[1].Source != "guides/beta.md" || resp.Unresolved[1].Line != 1 || resp.Unresolved[1].LineText != "Broken [[nope]] here" {
		t.Fatalf("Unresolved[1] = %+v", resp.Unresolved[1])
	}

	// Ambiguous
	if len(resp.Ambiguous) != 1 || resp.Ambiguous[0].Source != "guides/alpha.md" || resp.Ambiguous[0].LineText != "Also [[dup]]" || resp.Ambiguous[0].Resolution != api.AmbiguousKind || !slices.Equal(resp.Ambiguous[0].Candidates, []string{"a/dup.md", "b/dup.md"}) {
		t.Fatalf("Ambiguous = %+v", resp.Ambiguous)
	}

	// MissingFields: alpha is missing "count"; beta is missing kind/summary/tags (count=0 is present).
	if len(resp.MissingFields) != 2 {
		t.Fatalf("MissingFields = %+v, want 2", resp.MissingFields)
	}
	if resp.MissingFields[0].Path != "guides/alpha.md" || !slices.Equal(resp.MissingFields[0].Fields, []string{"count"}) {
		t.Fatalf("MissingFields[0] = %+v", resp.MissingFields[0])
	}
	if resp.MissingFields[1].Path != "guides/beta.md" || !slices.Equal(resp.MissingFields[1].Fields, []string{"kind", "summary", "tags"}) {
		t.Fatalf("MissingFields[1] = %+v", resp.MissingFields[1])
	}

	// StaleInbox: sorted by path; fresh-boundary (30 days) excluded.
	wantStale := []api.StaleItem{
		{Path: "inbox/missing-date.md", ImportedAt: "", AgeDays: -1},
		{Path: "inbox/old-date.md", ImportedAt: "2026-10-01", AgeDays: 60},
		{Path: "inbox/old-rfc3339.md", ImportedAt: "2026-10-20T09:00:00Z", AgeDays: 41},
		{Path: "inbox/old-yaml-time.md", ImportedAt: "2026-09-15", AgeDays: 76},
	}
	if !slices.Equal(resp.StaleInbox, wantStale) {
		t.Fatalf("StaleInbox = %+v, want %+v", resp.StaleInbox, wantStale)
	}

	// UnregisteredGenerated: sorted, unique, skips registered & top-level loose files.
	wantUnreg := []string{"generated/charts/", "generated/scratch/"}
	if !slices.Equal(resp.UnregisteredGenerated, wantUnreg) {
		t.Fatalf("UnregisteredGenerated = %v, want %v", resp.UnregisteredGenerated, wantUnreg)
	}

	// ExternalCommits stays empty non-nil slice.
	if resp.ExternalCommits == nil || len(resp.ExternalCommits) != 0 {
		t.Fatalf("ExternalCommits = %#v, want non-nil empty slice", resp.ExternalCommits)
	}

	// Space filter scopes Lint to the requested spaces.
	scoped := s.Lint(in, map[string]bool{"inbox": true}, now)
	if len(scoped.Unresolved) != 0 || len(scoped.Ambiguous) != 0 || len(scoped.MissingFields) != 0 || len(scoped.UnregisteredGenerated) != 0 {
		t.Fatalf("scoped lint leaked other spaces: %+v", scoped)
	}
	if len(scoped.StaleInbox) != 4 {
		t.Fatalf("scoped StaleInbox len = %d, want 4", len(scoped.StaleInbox))
	}
}

func TestLintEmptyJSONStability(t *testing.T) {
	for _, s := range []*Snapshot{nil, {}} {
		resp := s.Lint(LintInput{}, nil, time.Now())
		b, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal error: %v", err)
		}
		if strings.Contains(string(b), "null") {
			t.Fatalf("LintResponse JSON contains null: %s", string(b))
		}
	}
}

func TestMetaAndLookupFallback(t *testing.T) {
	mod := time.Date(2026, 6, 15, 8, 30, 0, 0, time.UTC)
	note := &Note{
		File: File{
			Path:    "Cooking/Bread.md",
			Space:   "recipes",
			Size:    512,
			ModTime: mod,
			SHA256:  "abc123",
		},
		Parsed: ofm.Parsed{
			Frontmatter: map[string]any{"kind": "recipe", "summary": "Sourdough loaf"},
			Tags:        []string{"baking"},
			Aliases:     []string{"Country Loaf"},
		},
		Title: "Bread",
	}
	attachment := &File{
		Path:    "Cooking/Photo.JPG",
		Space:   "recipes",
		Size:    1024,
		ModTime: mod,
		SHA256:  "def456",
	}

	for _, withLower := range []bool{true, false} {
		name := "with Lower map"
		if !withLower {
			name = "nil Lower map linear scan"
		}
		t.Run(name, func(t *testing.T) {
			s := makeTestSnapshot([]*File{attachment}, []*Note{note}, nil)
			if !withLower {
				s.Lower = nil
			}

			got, ok := s.Meta("cooking/bread.md")
			if !ok {
				t.Fatalf("Meta(cooking/bread.md) not found")
			}
			if got.Path != "Cooking/Bread.md" || got.Space != "recipes" || got.Title != "Bread" ||
				got.Kind != "recipe" || got.Summary != "Sourdough loaf" ||
				!got.IsNote || got.Untrusted || got.SHA256 != "abc123" || got.Size != 512 || !got.ModTime.Equal(mod) ||
				!slices.Equal(got.Tags, []string{"baking"}) || !slices.Equal(got.Aliases, []string{"Country Loaf"}) {
				t.Fatalf("unexpected note Meta: %+v", got)
			}

			// Mutating returned slices must not mutate snapshot.
			got.Tags[0] = "mutated"
			if s.Notes["Cooking/Bread.md"].Tags[0] != "baking" {
				t.Fatalf("mutating Meta.Tags mutated snapshot")
			}

			att, ok := s.Meta("COOKING/photo.jpg")
			if !ok {
				t.Fatalf("Meta(COOKING/photo.jpg) not found")
			}
			if att.IsNote || att.Title != "Photo.JPG" || att.Path != "Cooking/Photo.JPG" || att.Untrusted {
				t.Fatalf("unexpected attachment Meta: %+v", att)
			}

			if _, ok := s.Meta("missing/file.md"); ok {
				t.Fatalf("Meta(missing/file.md) unexpectedly succeeded")
			}
		})
	}

	var nilSnap *Snapshot
	if _, ok := nilSnap.Meta("any.md"); ok {
		t.Fatalf("nil snapshot Meta unexpectedly succeeded")
	}
}

func TestToAPILink(t *testing.T) {
	in := ResolvedLink{
		Link: ofm.Link{
			Line:     7,
			Raw:      "![[garden/soil#Ph|Soil pH]]",
			Target:   "garden/soil",
			Fragment: "Ph",
			Alias:    "Soil pH",
			Embed:    true,
		},
		Source: "garden/roses.md",
		Resolution: Resolution{
			Kind:       Ambiguous,
			Path:       "",
			Candidates: []string{"a/soil.md", "b/soil.md"},
		},
	}

	got := ToAPILink(in, "Check ![[garden/soil#Ph|Soil pH]] first.")
	if got.Source != "garden/roses.md" || got.Line != 7 || got.LineText != "Check ![[garden/soil#Ph|Soil pH]] first." ||
		got.Raw != "![[garden/soil#Ph|Soil pH]]" || got.Target != "garden/soil" || got.Fragment != "Ph" ||
		got.Alias != "Soil pH" || !got.Embed || got.Resolution != api.AmbiguousKind ||
		got.Resolved != "" || !slices.Equal(got.Candidates, []string{"a/soil.md", "b/soil.md"}) {
		t.Fatalf("unexpected ToAPILink result: %+v", got)
	}

	// Verify every ResolutionKind constant aligns with api.*Kind.
	kinds := [][2]string{
		{string(Resolved), api.ResolvedKind},
		{string(Unresolved), api.UnresolvedKind},
		{string(Ambiguous), api.AmbiguousKind},
		{string(ViaAlias), api.AliasKind},
		{string(Self), api.SelfKind},
	}
	for _, pair := range kinds {
		l := ToAPILink(ResolvedLink{Resolution: Resolution{Kind: ResolutionKind(pair[0]), Path: "x.md"}}, "")
		if l.Resolution != pair[1] || l.Resolved != "x.md" {
			t.Fatalf("kind %q -> got %q, want %q", pair[0], l.Resolution, pair[1])
		}
	}
}

func BenchmarkSearch1000Notes(b *testing.B) {
	topics := []string{"gardening", "compost", "tomato", "basil", "sourdough", "braising", "kyoto", "hiking", "fermentation", "pruning"}
	paragraph := "Grow seasonal herbs in well-drained soil with morning sunlight, steady watering, and organic mulch. " +
		"Keep simple kitchen notes on roasting vegetables, simmering broths, and baking crusty bread at home. " +
		"记录每个季节的种植观察、旅行路线和日常烹饪心得，方便以后随时查阅与回顾。\n"
	// ~3 KB per note.
	baseBody := strings.Repeat(paragraph, 10)

	notes := make([]*Note, 1000)
	for i := range notes {
		t1 := topics[i%len(topics)]
		t2 := topics[(i*3+1)%len(topics)]
		body := fmt.Sprintf("Note %d about %s and %s.\n%s", i, t1, t2, baseBody)
		notes[i] = &Note{
			File: File{
				Path:  fmt.Sprintf("notes/%s/item-%04d.md", t1, i),
				Space: "notes",
				Size:  int64(len(body)),
			},
			Parsed: ofm.Parsed{
				Frontmatter: map[string]any{
					"kind":    "note",
					"summary": fmt.Sprintf("Summary for %s and %s", t1, t2),
				},
				Aliases: []string{fmt.Sprintf("%s-%d", t1, i)},
				Tags:    []string{t1, t2},
			},
			Title:   fmt.Sprintf("item-%04d", i),
			Content: body,
			Lower:   strings.ToLower(body),
		}
	}
	s := makeTestSnapshot(nil, notes, nil)
	req := api.SearchRequest{Query: "tomato basil sourdough", Limit: 10}

	b.ResetTimer()
	for range b.N {
		resp := s.Search(req, nil)
		if resp.Total == 0 {
			b.Fatal("expected search hits")
		}
	}
}

func TestLintReportsTieBreakResolvedLinksAsAmbiguous(t *testing.T) {
	notes := []*Note{
		{File: File{Path: "a/src.md", Space: "root"}, Title: "src", Content: "x\nSee [[dup]]\n"},
		{File: File{Path: "a/dup.md", Space: "root"}, Title: "dup"},
		{File: File{Path: "b/dup.md", Space: "root"}, Title: "dup"},
	}
	out := map[string][]ResolvedLink{
		"a/src.md": {{
			Link:       ofm.Link{Line: 2, Raw: "[[dup]]", Target: "dup"},
			Source:     "a/src.md",
			Resolution: Resolution{Kind: Resolved, Path: "a/dup.md", Candidates: []string{"a/dup.md", "b/dup.md"}},
		}},
	}
	s := makeTestSnapshot(nil, notes, out)
	resp := s.Lint(LintInput{}, nil, time.Now())
	if len(resp.Unresolved) != 0 || len(resp.Ambiguous) != 1 {
		t.Fatalf("Unresolved=%+v Ambiguous=%+v", resp.Unresolved, resp.Ambiguous)
	}
	got := resp.Ambiguous[0]
	if got.Resolved != "a/dup.md" || got.LineText != "See [[dup]]" || !slices.Equal(got.Candidates, []string{"a/dup.md", "b/dup.md"}) {
		t.Errorf("Ambiguous[0] = %+v", got)
	}
}
