package index

import (
	"slices"

	"github.com/foolzzz/obs-srv/internal/osearch"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// SearchObsidian returns the notes matching an Obsidian-syntax query, sorted
// by path. Space, tag and where filters of the request apply on top; hits are
// unranked (Score 0, MatchedTerms 0).
func (s *Snapshot) SearchObsidian(q *osearch.Query, req api.SearchRequest, spaces map[string]bool) api.SearchResponse {
	resp := api.SearchResponse{Hits: []api.SearchHit{}}
	if s == nil || q == nil {
		return resp
	}
	reqTags := lowerSlice(req.Tags)

	var paths []string
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		if len(reqTags) > 0 && !hasAllTags(n.Tags, reqTags) {
			continue
		}
		if len(req.Where) > 0 && !matchesWhere(n.Frontmatter, req.Where) {
			continue
		}
		if q.Match(osearchDoc(p, n)) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)

	resp.Total = len(paths)
	limit := req.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	} else if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	if len(paths) > limit {
		paths = paths[:limit]
	}
	for _, p := range paths {
		n := s.Notes[p]
		f := s.Files[p]
		if f == nil {
			f = &n.File
		}
		resp.Hits = append(resp.Hits, api.SearchHit{
			NoteMeta: metaFromFile(p, f, n),
			Snippet:  q.Snippet(osearchDoc(p, n)),
		})
	}
	return resp
}

func osearchDoc(p string, n *Note) *osearch.Doc {
	if n.Path != "" {
		p = n.Path
	}
	d := &osearch.Doc{
		Path:        p,
		Content:     n.Content,
		Lower:       n.Lower,
		Frontmatter: n.Frontmatter,
		Tags:        n.Tags,
	}
	for _, h := range n.Headings {
		d.HeadingLines = append(d.HeadingLines, h.Line)
	}
	for _, t := range n.Tasks {
		d.Tasks = append(d.Tasks, osearch.Task{Status: t.Status, Text: t.Text})
	}
	return d
}
