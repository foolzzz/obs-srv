package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Obsidian-parity read operations: outline, aliases, orphans, deadends,
// folders, properties and tasks. Each validates input, applies zone filters
// (empty zones = all zones) and delegates to the index snapshot.

func (s *Service) Outline(ctx context.Context, req api.OutlineRequest) (api.OutlineResponse, error) {
	return api.OutlineResponse{}, ErrNotImplemented
}

func (s *Service) Aliases(ctx context.Context, req api.AliasesRequest) (api.AliasesResponse, error) {
	return api.AliasesResponse{}, ErrNotImplemented
}

func (s *Service) Orphans(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}

func (s *Service) Deadends(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}

func (s *Service) Folders(ctx context.Context, req api.FoldersRequest) (api.FoldersResponse, error) {
	return api.FoldersResponse{}, ErrNotImplemented
}

func (s *Service) Properties(ctx context.Context, req api.PropertiesRequest) (api.PropertiesResponse, error) {
	return api.PropertiesResponse{}, ErrNotImplemented
}

func (s *Service) Tasks(ctx context.Context, req api.TasksRequest) (api.TasksResponse, error) {
	return api.TasksResponse{}, ErrNotImplemented
}
