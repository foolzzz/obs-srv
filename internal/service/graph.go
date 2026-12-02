package service

import (
	"context"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Obsidian-parity read operations: outline, aliases, orphans, deadends,
// folders, properties and tasks. Each validates input, applies space filters
// (empty spaces = all spaces) and delegates to the index snapshot.

const (
	defaultTasksLimit = 500
	maxTasksLimit     = 5000
)

// Outline lists the headings of one note.
func (s *Service) Outline(ctx context.Context, req api.OutlineRequest) (api.OutlineResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.OutlineResponse{}, err
	}
	if strings.TrimSpace(req.Path) == "" {
		return api.OutlineResponse{}, api.Errorf(api.CodeBadRequest, "path must not be empty")
	}
	p, err := resolveRef(snap, req.Path, req.From)
	if err != nil {
		return api.OutlineResponse{}, err
	}
	if snap.Notes[p] == nil {
		return api.OutlineResponse{}, api.Errorf(api.CodeBadRequest, "%q is not a markdown note", p)
	}
	return api.OutlineResponse{Path: p, Headings: snap.Outline(p)}, nil
}

// Aliases lists frontmatter aliases with their notes.
func (s *Service) Aliases(ctx context.Context, req api.AliasesRequest) (api.AliasesResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.AliasesResponse{}, err
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.AliasesResponse{}, err
	}
	return api.AliasesResponse{Aliases: snap.Aliases(spaces)}, nil
}

// Orphans lists files that no other file links to.
func (s *Service) Orphans(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.PathsResponse{}, err
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.PathsResponse{}, err
	}
	return api.PathsResponse{Paths: snap.Orphans(spaces, req.All)}, nil
}

// Deadends lists notes that link to no other existing file.
func (s *Service) Deadends(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.PathsResponse{}, err
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.PathsResponse{}, err
	}
	return api.PathsResponse{Paths: snap.Deadends(spaces, req.All)}, nil
}

// Folders lists folders with the number of files and notes directly inside.
func (s *Service) Folders(ctx context.Context, req api.FoldersRequest) (api.FoldersResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.FoldersResponse{}, err
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.FoldersResponse{}, err
	}
	spaceOf := func(folder string) string { return s.Spaces.Of(folder + "/").Name }
	return api.FoldersResponse{Folders: snap.Folders(req.Prefix, spaces, spaceOf)}, nil
}

// Properties aggregates frontmatter properties across notes.
func (s *Service) Properties(ctx context.Context, req api.PropertiesRequest) (api.PropertiesResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.PropertiesResponse{}, err
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.PropertiesResponse{}, err
	}
	props, values := snap.Properties(spaces, req.Name)
	return api.PropertiesResponse{Properties: props, Values: values}, nil
}

// Tasks lists checkbox tasks.
func (s *Service) Tasks(ctx context.Context, req api.TasksRequest) (api.TasksResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.TasksResponse{}, err
	}
	switch req.Status {
	case "", "todo", "done":
	default:
		return api.TasksResponse{}, api.Errorf(api.CodeBadRequest, "status must be \"todo\", \"done\" or empty, got %q", req.Status)
	}
	switch {
	case req.Limit < 0:
		return api.TasksResponse{}, api.Errorf(api.CodeBadRequest, "limit must not be negative")
	case req.Limit == 0:
		req.Limit = defaultTasksLimit
	case req.Limit > maxTasksLimit:
		req.Limit = maxTasksLimit
	}
	spaces, err := s.spaceFilter(req.Spaces, true)
	if err != nil {
		return api.TasksResponse{}, err
	}
	resp, err := snap.Tasks(req, spaces)
	if err != nil {
		return api.TasksResponse{}, s.fail("tasks", err)
	}
	return resp, nil
}
