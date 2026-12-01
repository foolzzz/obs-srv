package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Git-backed history of a file: its commits, the content at a commit, and a
// diff between commits (or a commit and the current content).

func (s *Service) History(ctx context.Context, req api.HistoryRequest) (api.HistoryResponse, error) {
	return api.HistoryResponse{}, ErrNotImplemented
}

func (s *Service) HistoryRead(ctx context.Context, req api.HistoryReadRequest) (api.HistoryReadResponse, error) {
	return api.HistoryReadResponse{}, ErrNotImplemented
}

func (s *Service) HistoryDiff(ctx context.Context, req api.HistoryDiffRequest) (api.HistoryDiffResponse, error) {
	return api.HistoryDiffResponse{}, ErrNotImplemented
}
