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
	Outline(ctx context.Context, req api.OutlineRequest) (api.OutlineResponse, error)
	Aliases(ctx context.Context, req api.AliasesRequest) (api.AliasesResponse, error)
	Orphans(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error)
	Deadends(ctx context.Context, req api.GraphRequest) (api.PathsResponse, error)
	Folders(ctx context.Context, req api.FoldersRequest) (api.FoldersResponse, error)
	Properties(ctx context.Context, req api.PropertiesRequest) (api.PropertiesResponse, error)
	Tasks(ctx context.Context, req api.TasksRequest) (api.TasksResponse, error)
	WordCount(ctx context.Context, req api.WordCountRequest) (api.WordCountResponse, error)
	Templates(ctx context.Context, req api.TemplatesRequest) (api.TemplatesResponse, error)
	TemplateRead(ctx context.Context, req api.TemplateReadRequest) (api.TemplateReadResponse, error)
	Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error)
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
	Spaces  []string
}

func exportSrv(ctx context.Context, s SrvAPI) (*srvExport, error) {
	ls, err := s.Ls(ctx, api.LsRequest{})
	if err != nil {
		return nil, fmt.Errorf("obs-srv ls: %w", err)
	}
	exp := &srvExport{Entries: ls.Entries, Notes: map[string]*srvNote{}}
	spaceSet := map[string]bool{}
	var notePaths []string
	for _, e := range ls.Entries {
		if e.Space != "" {
			spaceSet[e.Space] = true
		}
		if e.IsNote {
			notePaths = append(notePaths, e.Path)
		}
	}
	for z := range spaceSet {
		exp.Spaces = append(exp.Spaces, z)
	}
	sort.Strings(exp.Spaces)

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
	if exp.Tags, err = s.Tags(ctx, api.TagsRequest{Spaces: exp.Spaces}); err != nil {
		return nil, fmt.Errorf("obs-srv tags: %w", err)
	}
	if exp.Lint, err = s.Lint(ctx, api.LintRequest{Spaces: exp.Spaces}); err != nil {
		return nil, fmt.Errorf("obs-srv lint: %w", err)
	}
	return exp, nil
}

// maxTasks is the largest page obs-srv returns for tasks.
const maxTasks = 5000

// srvExtra is what obs-srv answers for the categories besides links and tags.
// A failed call has an entry in Errors and an empty value.
type srvExtra struct {
	Orphans, OrphansAll   []string
	Deadends, DeadendsAll []string
	Aliases               []api.AliasEntry
	Folders               []string
	Properties            []api.PropertyInfo
	Tasks                 []api.Task
	TasksTruncated        bool
	Errors                map[string]string
}

// collectSrvExtra queries every space; scoping happens when comparing.
func collectSrvExtra(ctx context.Context, s SrvAPI) *srvExtra {
	x := &srvExtra{Errors: map[string]string{}}
	fail := func(cat string, err error) bool {
		if err != nil {
			x.Errors[cat] = err.Error()
		}
		return err == nil
	}
	if r, err := s.Orphans(ctx, api.GraphRequest{}); fail(CatOrphans, err) {
		x.Orphans = r.Paths
	}
	if r, err := s.Orphans(ctx, api.GraphRequest{All: true}); fail(CatOrphansAll, err) {
		x.OrphansAll = r.Paths
	}
	if r, err := s.Deadends(ctx, api.GraphRequest{}); fail(CatDeadends, err) {
		x.Deadends = r.Paths
	}
	if r, err := s.Deadends(ctx, api.GraphRequest{All: true}); fail(CatDeadendsAll, err) {
		x.DeadendsAll = r.Paths
	}
	if r, err := s.Aliases(ctx, api.AliasesRequest{}); fail(CatAliases, err) {
		x.Aliases = r.Aliases
	}
	if r, err := s.Folders(ctx, api.FoldersRequest{}); fail(CatFolders, err) {
		for _, f := range r.Folders {
			if p := strings.Trim(f.Path, "/"); p != "" {
				x.Folders = append(x.Folders, p)
			}
		}
	}
	if r, err := s.Properties(ctx, api.PropertiesRequest{}); fail(CatPropNames, err) {
		x.Properties = r.Properties
	}
	if r, err := s.Tasks(ctx, api.TasksRequest{Limit: maxTasks}); fail(CatTasks, err) {
		x.Tasks, x.TasksTruncated = r.Tasks, r.Truncated
	}
	return x
}
