// Package service is the single business layer behind both the REST API and
// the MCP adapter. It reads the caller from the context (auth.FromContext),
// validates input, enforces zone rules, labels untrusted content and turns
// index/store results into wire types. All errors are *api.Error.
package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// API is implemented by *Service and consumed by internal/server and
// internal/mcpsrv. pkg/api.Client implements the same method set over HTTP.
type API interface {
	Status(ctx context.Context) (api.StatusResponse, error)
	Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error)
	Grep(ctx context.Context, req api.GrepRequest) (api.GrepResponse, error)
	Ls(ctx context.Context, req api.LsRequest) (api.LsResponse, error)
	Read(ctx context.Context, req api.ReadRequest) (api.ReadResponse, error)
	Backlinks(ctx context.Context, req api.LinksRequest) (api.LinksResponse, error)
	Outlinks(ctx context.Context, req api.LinksRequest) (api.LinksResponse, error)
	Resolve(ctx context.Context, req api.ResolveRequest) (api.ResolveResponse, error)
	Tags(ctx context.Context, req api.TagsRequest) (api.TagsResponse, error)
	Lint(ctx context.Context, req api.LintRequest) (api.LintResponse, error)
	Apply(ctx context.Context, req api.ApplyRequest) (api.ApplyResponse, error)
}
