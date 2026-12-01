package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Obsidian Bases (.base files): list them, list a base's views, and evaluate a
// view (filters, properties, formulas, sort, limit) against the index.

func (s *Service) Bases(ctx context.Context, req api.BasesRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}

func (s *Service) BaseViews(ctx context.Context, req api.BaseViewsRequest) (api.BaseViewsResponse, error) {
	return api.BaseViewsResponse{}, ErrNotImplemented
}

func (s *Service) BaseQuery(ctx context.Context, req api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	return api.BaseQueryResponse{}, ErrNotImplemented
}
