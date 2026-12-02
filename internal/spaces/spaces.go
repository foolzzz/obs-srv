// Package spaces routes authenticated requests to one of several independent
// vaults ("spaces"). A Hub implements service.API on top of per-space
// services: it re-checks the key on every call, selects the space (header or
// tool argument, or the key's only space), and fans search and grep out over
// every bound space when no space is named.
package spaces

import (
	"context"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Space is one served space.
type Space struct {
	Name        string
	Description string
	API         service.API
	Ready       func() (bool, string)  // nil = ready
	HasZone     func(name string) bool // nil = every zone name is accepted
}

// zonesFor narrows a requested zone list to the zones this space has. ok is
// false when zones were requested and the space has none of them.
func (s *Space) zonesFor(requested []string) (zones []string, ok bool) {
	if len(requested) == 0 || s.HasZone == nil {
		return requested, true
	}
	for _, z := range requested {
		if s.HasZone(z) {
			zones = append(zones, z)
		}
	}
	return zones, len(zones) > 0
}

// State is an immutable view of what the server serves. A Hub swaps whole
// States, so a request always sees one consistent configuration.
type State struct {
	Auth   *auth.Registry
	Spaces map[string]*Space
}

// Hub is the multi-space front of the service layer.
type Hub struct {
	state atomic.Pointer[State]
	// Now is the clock for key expiry; nil = time.Now.
	Now func() time.Time
}

// NewHub returns a Hub serving st.
func NewHub(st *State) *Hub {
	h := &Hub{}
	h.state.Store(st)
	return h
}

// Swap atomically replaces the served state.
func (h *Hub) Swap(st *State) { h.state.Store(st) }

// State returns the current state.
func (h *Hub) State() *State { return h.state.Load() }

func (h *Hub) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// Authenticate verifies a bearer token against the current keys. The error is
// an *auth.Failure carrying the real reason; it must not be shown to clients.
func (h *Hub) Authenticate(token string) (auth.Principal, error) {
	return h.state.Load().Auth.Verify(token, h.now())
}

// Ready reports whether every space is ready, naming the first that is not.
func (h *Hub) Ready() (bool, string) {
	st := h.state.Load()
	names := make([]string, 0, len(st.Spaces))
	for n := range st.Spaces {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if r := st.Spaces[n].Ready; r != nil {
			if ok, why := r(); !ok {
				return false, fmt.Sprintf("space %s: %s", n, why)
			}
		}
	}
	return true, ""
}

type requestedKey struct{}

// WithRequested returns a context asking for space name; "" asks for none.
func WithRequested(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, requestedKey{}, name)
}

func requestedFrom(ctx context.Context) string {
	s, _ := ctx.Value(requestedKey{}).(string)
	return s
}

// Recorder lets the outermost HTTP middleware learn which space a request
// ended up on, for logs and metrics.
type Recorder struct{ space atomic.Pointer[string] }

// Space returns the recorded space ("*" for a fan-out, "" if none).
func (r *Recorder) Space() string {
	if p := r.space.Load(); p != nil {
		return *p
	}
	return ""
}

type recorderKey struct{}

// WithRecorder returns a context whose requests report their space to r.
func WithRecorder(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// RecorderFrom returns the recorder in ctx, or nil.
func RecorderFrom(ctx context.Context) *Recorder {
	r, _ := ctx.Value(recorderKey{}).(*Recorder)
	return r
}

func record(ctx context.Context, space string) {
	if r, _ := ctx.Value(recorderKey{}).(*Recorder); r != nil {
		r.space.Store(&space)
	}
}

// FanOutLabel is the space label of a request answered by several spaces.
const FanOutLabel = "*"

var errUnauthorized = func() *api.Error {
	return api.Errorf(api.CodeUnauthorized, "missing or invalid bearer token")
}

// ErrForbiddenSpace is returned for an unknown space and an unbound one
// alike, so a caller cannot probe which spaces exist.
func errForbiddenSpace() *api.Error {
	return api.Errorf(api.CodeForbidden, "no access to this space")
}

// current re-validates the context's principal against the live registry.
func (h *Hub) current(ctx context.Context) (*State, auth.Principal, error) {
	st := h.state.Load()
	p, ok := auth.PrincipalFrom(ctx)
	if !ok {
		return nil, p, errUnauthorized()
	}
	fresh, err := st.Auth.Lookup(p.User, p.Key, h.now())
	if err != nil {
		return nil, p, errUnauthorized()
	}
	return st, fresh, nil
}

func grants(st *State, p auth.Principal) []api.SpaceGrant {
	out := make([]api.SpaceGrant, 0, len(p.Spaces))
	for _, n := range p.Spaces { // sorted by the registry
		if sp := st.Spaces[n]; sp != nil {
			out = append(out, api.SpaceGrant{Name: n, Description: sp.Description})
		}
	}
	return out
}

// selection is the outcome of the space-selection rules.
type selection struct {
	st     *State
	p      auth.Principal
	spaces []*Space // one space, or several for a fan-out
}

// choose applies the space-selection table. fanOut says the operation may
// span all bound spaces when none is named.
func (h *Hub) choose(ctx context.Context, fanOut bool) (selection, error) {
	st, p, err := h.current(ctx)
	if err != nil {
		return selection{}, err
	}
	if name := requestedFrom(ctx); name != "" {
		if !api.ValidSpaceName(name) {
			return selection{}, api.Errorf(api.CodeBadRequest, "invalid space name")
		}
		sp := st.Spaces[name]
		if sp == nil || !p.Binds(name) {
			return selection{}, errForbiddenSpace()
		}
		return selection{st, p, []*Space{sp}}, nil
	}
	var bound []*Space
	for _, g := range grants(st, p) {
		bound = append(bound, st.Spaces[g.Name])
	}
	switch {
	case len(bound) == 0:
		return selection{}, errForbiddenSpace()
	case len(bound) == 1 || fanOut:
		return selection{st, p, bound}, nil
	}
	e := api.Errorf(api.CodeSpaceRequired, "this key is bound to several spaces; pass one in the %s header (or the space argument)", api.HeaderSpace)
	e.Details = grants(st, p)
	return selection{}, e
}

// spaceCtx prepares ctx for a call into one space's service.
func spaceCtx(ctx context.Context, sel selection) context.Context {
	return auth.WithCaller(ctx, sel.p.Caller())
}

func call[Req, Resp any](h *Hub, ctx context.Context, req Req, fn func(service.API, context.Context, Req) (Resp, error)) (Resp, error) {
	var zero Resp
	sel, err := h.choose(ctx, false)
	if err != nil {
		return zero, err
	}
	record(ctx, sel.spaces[0].Name)
	return fn(sel.spaces[0].API, spaceCtx(ctx, sel), req)
}

// Whoami describes the calling key and the spaces it is bound to.
func (h *Hub) Whoami(ctx context.Context) (api.WhoamiResponse, error) {
	st, p, err := h.current(ctx)
	if err != nil {
		return api.WhoamiResponse{}, err
	}
	return api.WhoamiResponse{User: p.User, Key: p.Key, Spaces: grants(st, p), Expires: p.Expires}, nil
}

// Describe lists the spaces bound to the context's key (fresh from the live
// configuration), or nil when the key is not valid.
func (h *Hub) Describe(ctx context.Context) []api.SpaceGrant {
	st, p, err := h.current(ctx)
	if err != nil {
		return nil
	}
	return grants(st, p)
}

// Search runs on the selected space, or on all bound spaces when the key has
// several and none is named. Merged hits sort by score (descending), space,
// then path; limit applies after merging and total is the sum.
func (h *Hub) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	sel, err := h.choose(ctx, true)
	if err != nil {
		return api.SearchResponse{}, err
	}
	if len(sel.spaces) == 1 {
		record(ctx, sel.spaces[0].Name)
		return sel.spaces[0].API.Search(spaceCtx(ctx, sel), req)
	}
	record(ctx, FanOutLabel)
	req.Limit = service.SearchLimit(req.Limit)
	out := api.SearchResponse{Hits: []api.SearchHit{}}
	asked := 0
	for _, sp := range sel.spaces {
		// A zone one space lacks must not fail the search of the others.
		zones, ok := sp.zonesFor(req.Zones)
		if !ok {
			continue
		}
		asked++
		sreq := req
		sreq.Zones = zones
		r, err := sp.API.Search(spaceCtx(ctx, sel), sreq)
		if err != nil {
			return api.SearchResponse{}, err
		}
		for _, hit := range r.Hits {
			hit.Space = sp.Name
			out.Hits = append(out.Hits, hit)
		}
		out.Total += r.Total
	}
	if asked == 0 { // no bound space has the zone: let a space report it
		return sel.spaces[0].API.Search(spaceCtx(ctx, sel), req)
	}
	sort.SliceStable(out.Hits, func(i, j int) bool {
		a, b := out.Hits[i], out.Hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Space != b.Space {
			return a.Space < b.Space
		}
		return a.Path < b.Path
	})
	if len(out.Hits) > req.Limit {
		out.Hits = out.Hits[:req.Limit]
	}
	return out, nil
}

// Grep runs on the selected space, or on all bound spaces in name order.
func (h *Hub) Grep(ctx context.Context, req api.GrepRequest) (api.GrepResponse, error) {
	sel, err := h.choose(ctx, true)
	if err != nil {
		return api.GrepResponse{}, err
	}
	if len(sel.spaces) == 1 {
		record(ctx, sel.spaces[0].Name)
		return sel.spaces[0].API.Grep(spaceCtx(ctx, sel), req)
	}
	record(ctx, FanOutLabel)
	req.Limit = service.GrepLimit(req.Limit)
	out := api.GrepResponse{Matches: []api.GrepMatch{}}
	asked := 0
	for _, sp := range sel.spaces {
		zones, ok := sp.zonesFor(req.Zones)
		if !ok {
			continue
		}
		asked++
		greq := req
		greq.Zones = zones
		r, err := sp.API.Grep(spaceCtx(ctx, sel), greq)
		if err != nil {
			return api.GrepResponse{}, err
		}
		out.Truncated = out.Truncated || r.Truncated
		for _, m := range r.Matches {
			if len(out.Matches) == req.Limit {
				out.Truncated = true
				break
			}
			m.Space = sp.Name
			out.Matches = append(out.Matches, m)
		}
	}
	if asked == 0 {
		return sel.spaces[0].API.Grep(spaceCtx(ctx, sel), req)
	}
	return out, nil
}

func (h *Hub) Status(ctx context.Context) (api.StatusResponse, error) {
	return call(h, ctx, struct{}{}, func(s service.API, c context.Context, _ struct{}) (api.StatusResponse, error) { return s.Status(c) })
}
func (h *Hub) Ls(ctx context.Context, r api.LsRequest) (api.LsResponse, error) {
	return call(h, ctx, r, service.API.Ls)
}
func (h *Hub) Read(ctx context.Context, r api.ReadRequest) (api.ReadResponse, error) {
	return call(h, ctx, r, service.API.Read)
}
func (h *Hub) Backlinks(ctx context.Context, r api.LinksRequest) (api.LinksResponse, error) {
	return call(h, ctx, r, service.API.Backlinks)
}
func (h *Hub) Outlinks(ctx context.Context, r api.LinksRequest) (api.LinksResponse, error) {
	return call(h, ctx, r, service.API.Outlinks)
}
func (h *Hub) Resolve(ctx context.Context, r api.ResolveRequest) (api.ResolveResponse, error) {
	return call(h, ctx, r, service.API.Resolve)
}
func (h *Hub) Tags(ctx context.Context, r api.TagsRequest) (api.TagsResponse, error) {
	return call(h, ctx, r, service.API.Tags)
}
func (h *Hub) Lint(ctx context.Context, r api.LintRequest) (api.LintResponse, error) {
	return call(h, ctx, r, service.API.Lint)
}
func (h *Hub) Apply(ctx context.Context, r api.ApplyRequest) (api.ApplyResponse, error) {
	return call(h, ctx, r, service.API.Apply)
}
func (h *Hub) Outline(ctx context.Context, r api.OutlineRequest) (api.OutlineResponse, error) {
	return call(h, ctx, r, service.API.Outline)
}
func (h *Hub) Aliases(ctx context.Context, r api.AliasesRequest) (api.AliasesResponse, error) {
	return call(h, ctx, r, service.API.Aliases)
}
func (h *Hub) Orphans(ctx context.Context, r api.GraphRequest) (api.PathsResponse, error) {
	return call(h, ctx, r, service.API.Orphans)
}
func (h *Hub) Deadends(ctx context.Context, r api.GraphRequest) (api.PathsResponse, error) {
	return call(h, ctx, r, service.API.Deadends)
}
func (h *Hub) Folders(ctx context.Context, r api.FoldersRequest) (api.FoldersResponse, error) {
	return call(h, ctx, r, service.API.Folders)
}
func (h *Hub) Properties(ctx context.Context, r api.PropertiesRequest) (api.PropertiesResponse, error) {
	return call(h, ctx, r, service.API.Properties)
}
func (h *Hub) Tasks(ctx context.Context, r api.TasksRequest) (api.TasksResponse, error) {
	return call(h, ctx, r, service.API.Tasks)
}
func (h *Hub) History(ctx context.Context, r api.HistoryRequest) (api.HistoryResponse, error) {
	return call(h, ctx, r, service.API.History)
}
func (h *Hub) HistoryRead(ctx context.Context, r api.HistoryReadRequest) (api.HistoryReadResponse, error) {
	return call(h, ctx, r, service.API.HistoryRead)
}
func (h *Hub) HistoryDiff(ctx context.Context, r api.HistoryDiffRequest) (api.HistoryDiffResponse, error) {
	return call(h, ctx, r, service.API.HistoryDiff)
}
func (h *Hub) WordCount(ctx context.Context, r api.WordCountRequest) (api.WordCountResponse, error) {
	return call(h, ctx, r, service.API.WordCount)
}
func (h *Hub) Templates(ctx context.Context, r api.TemplatesRequest) (api.TemplatesResponse, error) {
	return call(h, ctx, r, service.API.Templates)
}
func (h *Hub) TemplateRead(ctx context.Context, r api.TemplateReadRequest) (api.TemplateReadResponse, error) {
	return call(h, ctx, r, service.API.TemplateRead)
}
func (h *Hub) Daily(ctx context.Context, r api.DailyRequest) (api.DailyResponse, error) {
	return call(h, ctx, r, service.API.Daily)
}
func (h *Hub) Bases(ctx context.Context, r api.BasesRequest) (api.PathsResponse, error) {
	return call(h, ctx, r, service.API.Bases)
}
func (h *Hub) BaseViews(ctx context.Context, r api.BaseViewsRequest) (api.BaseViewsResponse, error) {
	return call(h, ctx, r, service.API.BaseViews)
}
func (h *Hub) BaseQuery(ctx context.Context, r api.BaseQueryRequest) (api.BaseQueryResponse, error) {
	return call(h, ctx, r, service.API.BaseQuery)
}

var _ service.API = (*Hub)(nil)
