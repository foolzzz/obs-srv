package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Word counts, templates and daily notes. Templates and daily notes follow the
// vault's Obsidian settings (.obsidian/templates.json, .obsidian/daily-notes.json).

func (s *Service) WordCount(ctx context.Context, req api.WordCountRequest) (api.WordCountResponse, error) {
	return api.WordCountResponse{}, ErrNotImplemented
}

func (s *Service) Templates(ctx context.Context, req api.TemplatesRequest) (api.TemplatesResponse, error) {
	return api.TemplatesResponse{}, ErrNotImplemented
}

func (s *Service) TemplateRead(ctx context.Context, req api.TemplateReadRequest) (api.TemplateReadResponse, error) {
	return api.TemplateReadResponse{}, ErrNotImplemented
}

func (s *Service) Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error) {
	return api.DailyResponse{}, ErrNotImplemented
}
