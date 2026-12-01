package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// SrvAPI is the subset of api.Client the comparison needs.
type SrvAPI interface {
	Ls(ctx context.Context, req api.LsRequest) (api.LsResponse, error)
	Read(ctx context.Context, req api.ReadRequest) (api.ReadResponse, error)
	Tags(ctx context.Context, req api.TagsRequest) (api.TagsResponse, error)
	Lint(ctx context.Context, req api.LintRequest) (api.LintResponse, error)
	Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error)
}

const readBatch = 20

type srvNote struct {
	Meta        api.NoteMeta
	Links       []api.Link
	Frontmatter map[string]any
}

// srvExport is everything fetched from obs-srv.
type srvExport struct {
	Entries []api.NoteMeta
	Notes   map[string]*srvNote // key: lower-case path
	Tags    api.TagsResponse
	Lint    api.LintResponse
	Zones   []string
}

func exportSrv(ctx context.Context, s SrvAPI) (*srvExport, error) {
	ls, err := s.Ls(ctx, api.LsRequest{})
	if err != nil {
		return nil, fmt.Errorf("obs-srv ls: %w", err)
	}
	exp := &srvExport{Entries: ls.Entries, Notes: map[string]*srvNote{}}
	zoneSet := map[string]bool{}
	var notePaths []string
	for _, e := range ls.Entries {
		if e.Zone != "" {
			zoneSet[e.Zone] = true
		}
		if e.IsNote {
			notePaths = append(notePaths, e.Path)
		}
	}
	for z := range zoneSet {
		exp.Zones = append(exp.Zones, z)
	}
	sort.Strings(exp.Zones)

	for i := 0; i < len(notePaths); i += readBatch {
		end := min(i+readBatch, len(notePaths))
		resp, err := s.Read(ctx, api.ReadRequest{Paths: notePaths[i:end]})
		if err != nil {
			return nil, fmt.Errorf("obs-srv read: %w", err)
		}
		for _, r := range resp.Results {
			exp.Notes[strings.ToLower(r.Path)] = &srvNote{Meta: r.NoteMeta, Links: r.Outlinks, Frontmatter: r.Frontmatter}
		}
	}
	if exp.Tags, err = s.Tags(ctx, api.TagsRequest{Zones: exp.Zones}); err != nil {
		return nil, fmt.Errorf("obs-srv tags: %w", err)
	}
	if exp.Lint, err = s.Lint(ctx, api.LintRequest{Zones: exp.Zones}); err != nil {
		return nil, fmt.Errorf("obs-srv lint: %w", err)
	}
	return exp, nil
}
