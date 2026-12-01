package service

import (
	"context"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// ErrNotImplemented is returned by operations that are not implemented yet.
var ErrNotImplemented = api.Errorf(api.CodeInternal, "not implemented")

// Unimplemented implements every API method with ErrNotImplemented. Test fakes
// embed it so that adding a method to API does not break them.
type Unimplemented struct{}

var _ API = Unimplemented{}

func (Unimplemented) Status(context.Context) (api.StatusResponse, error) {
	return api.StatusResponse{}, ErrNotImplemented
}
func (Unimplemented) Search(context.Context, api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{}, ErrNotImplemented
}
func (Unimplemented) Grep(context.Context, api.GrepRequest) (api.GrepResponse, error) {
	return api.GrepResponse{}, ErrNotImplemented
}
func (Unimplemented) Ls(context.Context, api.LsRequest) (api.LsResponse, error) {
	return api.LsResponse{}, ErrNotImplemented
}
func (Unimplemented) Read(context.Context, api.ReadRequest) (api.ReadResponse, error) {
	return api.ReadResponse{}, ErrNotImplemented
}
func (Unimplemented) Backlinks(context.Context, api.LinksRequest) (api.LinksResponse, error) {
	return api.LinksResponse{}, ErrNotImplemented
}
func (Unimplemented) Outlinks(context.Context, api.LinksRequest) (api.LinksResponse, error) {
	return api.LinksResponse{}, ErrNotImplemented
}
func (Unimplemented) Resolve(context.Context, api.ResolveRequest) (api.ResolveResponse, error) {
	return api.ResolveResponse{}, ErrNotImplemented
}
func (Unimplemented) Tags(context.Context, api.TagsRequest) (api.TagsResponse, error) {
	return api.TagsResponse{}, ErrNotImplemented
}
func (Unimplemented) Lint(context.Context, api.LintRequest) (api.LintResponse, error) {
	return api.LintResponse{}, ErrNotImplemented
}
func (Unimplemented) Apply(context.Context, api.ApplyRequest) (api.ApplyResponse, error) {
	return api.ApplyResponse{}, ErrNotImplemented
}
func (Unimplemented) Outline(context.Context, api.OutlineRequest) (api.OutlineResponse, error) {
	return api.OutlineResponse{}, ErrNotImplemented
}
func (Unimplemented) Aliases(context.Context, api.AliasesRequest) (api.AliasesResponse, error) {
	return api.AliasesResponse{}, ErrNotImplemented
}
func (Unimplemented) Orphans(context.Context, api.GraphRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}
func (Unimplemented) Deadends(context.Context, api.GraphRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}
func (Unimplemented) Folders(context.Context, api.FoldersRequest) (api.FoldersResponse, error) {
	return api.FoldersResponse{}, ErrNotImplemented
}
func (Unimplemented) Properties(context.Context, api.PropertiesRequest) (api.PropertiesResponse, error) {
	return api.PropertiesResponse{}, ErrNotImplemented
}
func (Unimplemented) Tasks(context.Context, api.TasksRequest) (api.TasksResponse, error) {
	return api.TasksResponse{}, ErrNotImplemented
}
func (Unimplemented) History(context.Context, api.HistoryRequest) (api.HistoryResponse, error) {
	return api.HistoryResponse{}, ErrNotImplemented
}
func (Unimplemented) HistoryRead(context.Context, api.HistoryReadRequest) (api.HistoryReadResponse, error) {
	return api.HistoryReadResponse{}, ErrNotImplemented
}
func (Unimplemented) HistoryDiff(context.Context, api.HistoryDiffRequest) (api.HistoryDiffResponse, error) {
	return api.HistoryDiffResponse{}, ErrNotImplemented
}
func (Unimplemented) WordCount(context.Context, api.WordCountRequest) (api.WordCountResponse, error) {
	return api.WordCountResponse{}, ErrNotImplemented
}
func (Unimplemented) Templates(context.Context, api.TemplatesRequest) (api.TemplatesResponse, error) {
	return api.TemplatesResponse{}, ErrNotImplemented
}
func (Unimplemented) TemplateRead(context.Context, api.TemplateReadRequest) (api.TemplateReadResponse, error) {
	return api.TemplateReadResponse{}, ErrNotImplemented
}
func (Unimplemented) Daily(context.Context, api.DailyRequest) (api.DailyResponse, error) {
	return api.DailyResponse{}, ErrNotImplemented
}
func (Unimplemented) Bases(context.Context, api.BasesRequest) (api.PathsResponse, error) {
	return api.PathsResponse{}, ErrNotImplemented
}
func (Unimplemented) BaseViews(context.Context, api.BaseViewsRequest) (api.BaseViewsResponse, error) {
	return api.BaseViewsResponse{}, ErrNotImplemented
}
func (Unimplemented) BaseQuery(context.Context, api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	return api.BaseQueryResponse{}, ErrNotImplemented
}
