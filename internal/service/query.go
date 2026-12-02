package service

import (
	"context"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/zone"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// zoneFilter returns the zone membership set for a request. When allIfEmpty
// is set an empty request selects every zone (nil set); otherwise it selects
// the zones searched by default.
func (s *Service) zoneFilter(requested []string, allIfEmpty bool) (map[string]bool, error) {
	if len(requested) == 0 && allIfEmpty {
		return nil, nil
	}
	return s.Zones.Filter(requested)
}

// Search finds notes: keyword mode ranks them by query terms, obsidian mode
// evaluates Obsidian search syntax and sorts by path.
func (s *Service) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.SearchResponse{}, err
	}
	if req, err = normalizeSearch(req); err != nil {
		return api.SearchResponse{}, err
	}
	zones, err := s.zoneFilter(req.Zones, false)
	if err != nil {
		return api.SearchResponse{}, err
	}
	var resp api.SearchResponse
	if req.Mode == api.SearchObsidian {
		q, err := parseObsidianQuery(req.Query)
		if err != nil {
			return api.SearchResponse{}, err
		}
		resp = snap.SearchObsidian(q, req, zones)
	} else {
		resp = snap.Search(req, zones)
	}
	if resp.Hits == nil {
		resp.Hits = []api.SearchHit{}
	}
	for i := range resp.Hits {
		resp.Hits[i].Untrusted = s.untrusted(resp.Hits[i].Zone)
		resp.Hits[i].Space = s.Space
	}
	return resp, nil
}

// Grep runs an RE2 pattern over notes.
func (s *Service) Grep(ctx context.Context, req api.GrepRequest) (api.GrepResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.GrepResponse{}, err
	}
	if req, err = normalizeGrep(req); err != nil {
		return api.GrepResponse{}, err
	}
	zones, err := s.zoneFilter(req.Zones, false)
	if err != nil {
		return api.GrepResponse{}, err
	}
	resp, err := snap.Grep(req, zones)
	if err != nil {
		return api.GrepResponse{}, s.fail("grep", err)
	}
	if resp.Matches == nil {
		resp.Matches = []api.GrepMatch{}
	}
	for i := range resp.Matches {
		resp.Matches[i].Space = s.Space
	}
	return resp, nil
}

// Ls lists files; an empty zone list means every zone.
func (s *Service) Ls(ctx context.Context, req api.LsRequest) (api.LsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.LsResponse{}, err
	}
	zones, err := s.zoneFilter(req.Zones, true)
	if err != nil {
		return api.LsResponse{}, err
	}
	resp, err := snap.Ls(req, zones)
	if err != nil {
		// The only caller-controlled input that can fail is the glob.
		if e, ok := err.(*api.Error); ok {
			return api.LsResponse{}, e
		}
		return api.LsResponse{}, api.Errorf(api.CodeBadRequest, "invalid glob: %v", err)
	}
	if resp.Entries == nil {
		resp.Entries = []api.NoteMeta{}
	}
	for i := range resp.Entries {
		resp.Entries[i].Untrusted = s.untrusted(resp.Entries[i].Zone)
	}
	return resp, nil
}

// Tags aggregates tags; an empty zone list means every zone.
func (s *Service) Tags(ctx context.Context, req api.TagsRequest) (api.TagsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.TagsResponse{}, err
	}
	zones, err := s.zoneFilter(req.Zones, true)
	if err != nil {
		return api.TagsResponse{}, err
	}
	resp := snap.Tags(zones)
	if resp.Tags == nil {
		resp.Tags = []api.TagCount{}
	}
	return resp, nil
}

// Backlinks lists the links pointing at a note or file.
func (s *Service) Backlinks(ctx context.Context, req api.LinksRequest) (api.LinksResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.LinksResponse{}, err
	}
	p, err := resolveRef(snap, req.Path, req.From)
	if err != nil {
		return api.LinksResponse{}, err
	}
	return linksResponse(snap, p, snap.In[p]), nil
}

// Outlinks lists the links written in a note, with their resolution.
func (s *Service) Outlinks(ctx context.Context, req api.LinksRequest) (api.LinksResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.LinksResponse{}, err
	}
	p, err := resolveRef(snap, req.Path, req.From)
	if err != nil {
		return api.LinksResponse{}, err
	}
	return linksResponse(snap, p, snap.Out[p]), nil
}

func linksResponse(snap *index.Snapshot, p string, links []index.ResolvedLink) api.LinksResponse {
	resp := api.LinksResponse{Path: p, Links: make([]api.Link, 0, len(links))}
	for _, l := range links {
		text := ""
		if n := snap.Notes[l.Source]; n != nil {
			text = nthLine(n.Content, l.Line)
		}
		resp.Links = append(resp.Links, index.ToAPILink(l, text))
	}
	return resp
}

// Resolve resolves link text, bare or in [[...]] form, relative to From.
func (s *Service) Resolve(ctx context.Context, req api.ResolveRequest) (api.ResolveResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.ResolveResponse{}, err
	}
	if strings.TrimSpace(req.Link) == "" {
		return api.ResolveResponse{}, api.Errorf(api.CodeBadRequest, "link must not be empty")
	}
	inner, _ := linkInner(req.Link)
	target, _, _, _ := ofm.SplitTarget(inner)
	var res index.Resolution
	if target == "" {
		if req.From == "" {
			return api.ResolveResponse{}, api.Errorf(api.CodeBadRequest, "link %q has no target and no source note was given", req.Link)
		}
		res = index.Resolution{Kind: index.Self, Path: req.From}
	} else {
		res = snap.Resolve(target, req.From)
	}
	return api.ResolveResponse{Resolution: string(res.Kind), Resolved: res.Path, Candidates: res.Candidates}, nil
}

// lintLookback is how far back Lint reports external commits.
const lintLookback = 7 * 24 * time.Hour

// lintInput derives the snapshot's lint rules from the zone set.
func lintInput(zones []zone.Zone) index.LintInput {
	in := index.LintInput{RequiredFields: map[string][]string{}, StaleDays: map[string]int{}}
	for _, z := range zones {
		if len(z.RequiredFields) > 0 {
			in.RequiredFields[z.Name] = z.RequiredFields
		}
		if z.StaleDays > 0 {
			in.StaleDays[z.Name] = z.StaleDays
		}
		if in.GeneratedZone == "" && z.Write == zone.WriteRegistered {
			in.GeneratedZone = z.Name
			in.Registered = z.Registered
		}
	}
	return in
}

// Lint reports vault health problems plus recent external commits.
func (s *Service) Lint(ctx context.Context, req api.LintRequest) (api.LintResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.LintResponse{}, err
	}
	zones, err := s.zoneFilter(req.Zones, true)
	if err != nil {
		return api.LintResponse{}, err
	}
	now := s.Now()
	resp := snap.Lint(lintInput(s.Zones.All()), zones, now)
	resp.ExternalCommits = []api.CommitInfo{}
	if s.Git != nil {
		entries, err := s.Git.Log(ctx, now.Add(-lintLookback), s.ExternalAuthor)
		if err != nil {
			s.Metrics.GitError("log")
			return api.LintResponse{}, s.fail("lint", err)
		}
		for _, e := range entries {
			resp.ExternalCommits = append(resp.ExternalCommits,
				api.CommitInfo{Hash: e.Hash, Author: e.Author, Time: e.Time, Subject: e.Subject})
		}
	}
	return resp, nil
}
