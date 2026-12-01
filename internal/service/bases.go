package service

import (
	"context"
	"errors"
	"path"
	"sort"
	"strings"

	"github.com/foolzzz/obs-srv/internal/bases"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Obsidian Bases (.base files): list them, list a base's views, and evaluate a
// view (filters, properties, formulas, sort, limit) against the index.

// Bases lists the .base files of the vault, sorted by path.
func (s *Service) Bases(ctx context.Context, req api.BasesRequest) (api.PathsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.PathsResponse{}, err
	}
	paths := []string{}
	for p := range snap.Files {
		if isBaseFile(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return api.PathsResponse{Paths: paths}, nil
}

// BaseViews lists the views of one .base file.
func (s *Service) BaseViews(ctx context.Context, req api.BaseViewsRequest) (api.BaseViewsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.BaseViewsResponse{}, err
	}
	p, b, err := s.loadBase(snap, req.Path)
	if err != nil {
		return api.BaseViewsResponse{}, err
	}
	views := make([]api.BaseView, 0, len(b.Views()))
	for _, v := range b.Views() {
		views = append(views, api.BaseView{Name: v.Name, Type: v.Type})
	}
	return api.BaseViewsResponse{Path: p, Views: views}, nil
}

// BaseQuery evaluates one view of a .base file over every file of the vault.
func (s *Service) BaseQuery(ctx context.Context, req api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.BaseQueryResponse{}, err
	}
	p, b, err := s.loadBase(snap, req.Path)
	if err != nil {
		return api.BaseQueryResponse{}, err
	}
	res, err := b.Query(req.View, baseCandidates(snap), s.Now())
	if err != nil {
		if errors.Is(err, bases.ErrViewNotFound) {
			return api.BaseQueryResponse{}, api.Errorf(api.CodeNotFound, "%s: %v", p, err)
		}
		return api.BaseQueryResponse{}, api.Errorf(api.CodeBadRequest, "%s: %v", p, err)
	}
	out := api.BaseQueryResponse{Path: p, View: res.View, Columns: res.Columns, Rows: make([]api.BaseRow, len(res.Rows))}
	for i, r := range res.Rows {
		out.Rows[i] = api.BaseRow{Path: r.Path, Values: r.Values}
	}
	return out, nil
}

func isBaseFile(p string) bool { return strings.EqualFold(path.Ext(p), ".base") }

// loadBase resolves a .base path, reads it from disk and parses it.
func (s *Service) loadBase(snap *index.Snapshot, rawPath string) (string, *bases.Base, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", nil, api.Errorf(api.CodeBadRequest, "path must not be empty")
	}
	p, err := vault.CleanPath(rawPath)
	if err != nil {
		return "", nil, err
	}
	if !isBaseFile(p) {
		return "", nil, api.Errorf(api.CodeBadRequest, "%q is not a .base file", p)
	}
	exact, ok := snap.Lookup(p)
	if !ok {
		return "", nil, api.Errorf(api.CodeNotFound, "base %q not found", p)
	}
	text, err := s.readTextFile(exact)
	if err != nil {
		return "", nil, err
	}
	b, err := bases.Parse([]byte(text))
	if err != nil {
		return "", nil, api.Errorf(api.CodeBadRequest, "%s: %v", exact, err)
	}
	return exact, b, nil
}

// baseCandidates turns every file of the snapshot into an evaluator file.
func baseCandidates(snap *index.Snapshot) []*bases.File {
	files := make([]*bases.File, 0, len(snap.Files))
	for p, f := range snap.Files {
		bf := &bases.File{Path: p, Size: f.Size, MTime: f.ModTime}
		if n := snap.Notes[p]; n != nil {
			bf.Frontmatter = n.Frontmatter
			bf.Tags = inlineFirstTags(n)
			out := snap.Out[p]
			bf.Links = func() []bases.Link {
				links := make([]bases.Link, len(out))
				for i, l := range out {
					links[i] = bases.Link{Target: l.Target, Resolved: l.Resolution.Path}
				}
				return links
			}
		}
		files = append(files, bf)
	}
	return files
}

// inlineFirstTags orders a note's tags as Obsidian's file.tags does: inline
// tags first, then the frontmatter ones.
func inlineFirstTags(n *index.Note) []string {
	var fm []string
	switch v := n.Frontmatter["tags"].(type) {
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				fm = append(fm, strings.TrimPrefix(s, "#"))
			}
		}
	case string:
		for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
			fm = append(fm, strings.TrimPrefix(s, "#"))
		}
	}
	inFM := make(map[string]bool, len(fm))
	for _, t := range fm {
		inFM[strings.ToLower(t)] = true
	}
	var out []string
	for _, t := range n.Tags {
		if !inFM[strings.ToLower(t)] {
			out = append(out, t)
		}
	}
	return append(out, fm...)
}
