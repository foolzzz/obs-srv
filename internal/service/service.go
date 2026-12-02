// Package service is the single business layer behind both the REST API and
// the MCP adapter. It reads the caller from the context (auth.FromContext),
// validates input, enforces space rules, labels untrusted content and turns
// index/store results into wire types. All errors are *api.Error.
package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/space"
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

	Outline(ctx context.Context, req api.OutlineRequest) (api.OutlineResponse, error)
	Aliases(ctx context.Context, req api.AliasesRequest) (api.AliasesResponse, error)
	Orphans(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error)
	Deadends(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error)
	Folders(ctx context.Context, req api.FoldersRequest) (api.FoldersResponse, error)
	Properties(ctx context.Context, req api.PropertiesRequest) (api.PropertiesResponse, error)
	Tasks(ctx context.Context, req api.TasksRequest) (api.TasksResponse, error)
	History(ctx context.Context, req api.HistoryRequest) (api.HistoryResponse, error)
	HistoryRead(ctx context.Context, req api.HistoryReadRequest) (api.HistoryReadResponse, error)
	HistoryDiff(ctx context.Context, req api.HistoryDiffRequest) (api.HistoryDiffResponse, error)

	WordCount(ctx context.Context, req api.WordCountRequest) (api.WordCountResponse, error)
	Templates(ctx context.Context, req api.TemplatesRequest) (api.TemplatesResponse, error)
	TemplateRead(ctx context.Context, req api.TemplateReadRequest) (api.TemplateReadResponse, error)
	Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error)
	Bases(ctx context.Context, req api.BasesRequest) (api.PathsResponse, error)
	BaseViews(ctx context.Context, req api.BaseViewsRequest) (api.BaseViewsResponse, error)
	BaseQuery(ctx context.Context, req api.BaseQueryRequest) (api.BaseQueryResponse, error)
}

// Index is the part of *index.Index the service needs.
type Index interface {
	Current() *index.Snapshot
	Scan(ctx context.Context) ([]string, error)
	Refresh(ctx context.Context, paths []string) ([]string, error)
}

// Store is the part of *store.Store the service needs.
type Store interface {
	Apply(ctx context.Context, caller string, req api.ApplyRequest) (api.ApplyResponse, error)
}

// Git is the part of *gitx.Git the service needs. It may be nil.
type Git interface {
	Head(ctx context.Context) (string, error)
	Log(ctx context.Context, since time.Time, author string) ([]gitx.LogEntry, error)
}

// Deps carries everything New needs.
type Deps struct {
	Vault  string // name of the vault this service serves; stamped on search hits, grep matches and status
	Index  Index
	Store  Store
	Git    Git // optional
	Spaces *space.Set

	Root           string // vault directory; used to read non-note text files
	ReadOnly       bool
	MaxReadBytes   int // per read result; default 256 KiB
	Version        string
	ExternalAuthor string
	Now            func() time.Time // default time.Now
	Location       *time.Location   // zone for "today" in daily notes and template dates; default time.Local
	LastScan       func() time.Time // optional; default is the snapshot's BuiltAt
	Metrics        *metrics.Metrics // optional
	Logger         *slog.Logger     // optional
}

// Service implements API.
type Service struct {
	Deps
	log *slog.Logger
}

// New returns a Service. Spaces and Index are required.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.MaxReadBytes <= 0 {
		d.MaxReadBytes = 256 << 10
	}
	if d.Location == nil {
		d.Location = time.Local
	}
	if d.ExternalAuthor == "" {
		d.ExternalAuthor = "external"
	}
	l := d.Logger
	if l == nil {
		l = slog.Default()
	}
	return &Service{Deps: d, log: l}
}

// begin returns the caller and current snapshot, or the error every method
// shares: no caller -> unauthorized, no snapshot yet -> not_ready.
func (s *Service) begin(ctx context.Context) (auth.Caller, *index.Snapshot, error) {
	c, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Caller{}, nil, api.Errorf(api.CodeUnauthorized, "no authenticated caller")
	}
	snap := s.Index.Current()
	if snap == nil {
		return c, nil, api.Errorf(api.CodeNotReady, "index is not ready")
	}
	return c, snap, nil
}

// fail converts an arbitrary error to *api.Error. Details of internal errors
// are logged, not sent to the caller.
func (s *Service) fail(op string, err error) error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*api.Error); ok {
		return e
	}
	if e := api.AsError(err); e.Code != api.CodeInternal {
		return e
	}
	s.log.Error("internal error", "op", op, "err", err.Error())
	return api.Errorf(api.CodeInternal, "internal error")
}

func (s *Service) untrusted(spaceName string) bool {
	z, ok := s.Spaces.Get(spaceName)
	return ok && z.Untrusted
}

// Status reports counts, mode, last scan and the head commit.
func (s *Service) Status(ctx context.Context) (api.StatusResponse, error) {
	c, snap, err := s.begin(ctx)
	if err != nil {
		return api.StatusResponse{}, err
	}
	resp := api.StatusResponse{
		Version:  s.Version,
		Notes:    len(snap.Notes),
		Files:    len(snap.Files),
		ReadOnly: s.ReadOnly,
		LastScan: snap.BuiltAt,
		Caller:   c.Name,
		Key:      c.Key,
		Vault:    s.Vault,
	}
	if s.LastScan != nil {
		if t := s.LastScan(); !t.IsZero() {
			resp.LastScan = t
		}
	}
	if s.Git != nil {
		head, err := s.Git.Head(ctx)
		if err != nil {
			s.Metrics.GitError("head")
			s.log.Warn("git head failed", "err", err.Error())
		} else {
			resp.HeadCommit = head
		}
	}
	return resp, nil
}
