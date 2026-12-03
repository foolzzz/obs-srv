// Package vaults routes authenticated requests to one of several independent
// vaults. A Hub implements service.API on top of per-vault
// services: it re-checks the key on every call, selects the vault (header or
// tool argument, or the key's only vault), and fans search and grep out over
// every bound vault when no vault is named.
package vaults

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Vault is one served vault.
type Vault struct {
	Name        string
	Description string
	API         service.API
	Ready       func() (bool, string)  // nil = ready
	HasSpace    func(name string) bool // nil = every space name is accepted
	Spaces      []api.SpaceInfo        // shown in whoami and the MCP instructions
}

// spacesFor narrows a requested space list to the spaces this vault has. ok is
// false when spaces were requested and the vault has none of them.
func (s *Vault) spacesFor(requested []string) (spaces []string, ok bool) {
	if len(requested) == 0 || s.HasSpace == nil {
		return requested, true
	}
	for _, z := range requested {
		if s.HasSpace(z) {
			spaces = append(spaces, z)
		}
	}
	return spaces, len(spaces) > 0
}

// State is an immutable view of what the server serves. A Hub swaps whole
// States, so a request always sees one consistent configuration.
type State struct {
	Auth   *auth.Registry
	Vaults map[string]*Vault
}

// Hub is the multi-vault front of the service layer.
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

// Ready reports whether every vault is ready, naming the first that is not.
func (h *Hub) Ready() (bool, string) {
	st := h.state.Load()
	names := make([]string, 0, len(st.Vaults))
	for n := range st.Vaults {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if r := st.Vaults[n].Ready; r != nil {
			if ok, why := r(); !ok {
				return false, fmt.Sprintf("vault %s: %s", n, why)
			}
		}
	}
	return true, ""
}

type requestedKey struct{}

// WithRequested returns a context asking for vault name; "" asks for none.
func WithRequested(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, requestedKey{}, name)
}

func requestedFrom(ctx context.Context) string {
	s, _ := ctx.Value(requestedKey{}).(string)
	return s
}

// Recorder lets the outermost HTTP middleware learn which vault a request
// ended up on, for logs and metrics.
type Recorder struct {
	vault atomic.Pointer[string]

	mu       sync.Mutex
	searches []SearchEvent
}

// SearchEvent is one successful search or grep: the operation, the query or
// pattern as the client sent it, and the number of matches (the total when the
// service knows it, else the number returned).
type SearchEvent struct {
	Op      string
	Query   string
	Results int
}

// Searches returns the searches recorded so far. An MCP request can carry
// several tool calls, so there can be more than one.
func (r *Recorder) Searches() []SearchEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SearchEvent(nil), r.searches...)
}

// RecordSearch reports a successful search-type call to the request's recorder.
func RecordSearch(ctx context.Context, op, query string, results int) {
	if r, _ := ctx.Value(recorderKey{}).(*Recorder); r != nil {
		r.mu.Lock()
		r.searches = append(r.searches, SearchEvent{Op: op, Query: query, Results: results})
		r.mu.Unlock()
	}
}

// Vault returns the recorded vault ("*" for a fan-out, "" if none).
func (r *Recorder) Vault() string {
	if p := r.vault.Load(); p != nil {
		return *p
	}
	return ""
}

type recorderKey struct{}

// WithRecorder returns a context whose requests report their vault to r.
func WithRecorder(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// RecorderFrom returns the recorder in ctx, or nil.
func RecorderFrom(ctx context.Context) *Recorder {
	r, _ := ctx.Value(recorderKey{}).(*Recorder)
	return r
}

func record(ctx context.Context, vault string) {
	if r, _ := ctx.Value(recorderKey{}).(*Recorder); r != nil {
		r.vault.Store(&vault)
	}
}

// FanOutLabel is the vault label of a request answered by several vaults.
const FanOutLabel = "*"

var errUnauthorized = func() *api.Error {
	return api.Errorf(api.CodeUnauthorized, "missing or invalid bearer token")
}

// ErrForbiddenVault is returned for an unknown vault and an unbound one
// alike, so a caller cannot probe which vaults exist.
func errForbiddenVault() *api.Error {
	return api.Errorf(api.CodeForbidden, "no access to this vault")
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

func grants(st *State, p auth.Principal) []api.VaultGrant {
	out := make([]api.VaultGrant, 0, len(p.Vaults))
	for _, n := range p.Vaults { // sorted by the registry
		if sp := st.Vaults[n]; sp != nil {
			g := api.VaultGrant{Name: n, Description: sp.Description, Spaces: sp.Spaces}
			if ws, limited := p.WriteScope(n); limited {
				g.WriteSpaces = &ws
			}
			out = append(out, g)
		}
	}
	return out
}

// selection is the outcome of the vault-selection rules.
type selection struct {
	st     *State
	p      auth.Principal
	vaults []*Vault // one vault, or several for a fan-out
}

// choose applies the vault-selection table. fanOut says the operation may
// span all bound vaults when none is named.
func (h *Hub) choose(ctx context.Context, fanOut bool) (selection, error) {
	st, p, err := h.current(ctx)
	if err != nil {
		return selection{}, err
	}
	if name := requestedFrom(ctx); name != "" {
		if !api.ValidVaultName(name) {
			return selection{}, api.Errorf(api.CodeBadRequest, "invalid vault name")
		}
		sp := st.Vaults[name]
		if sp == nil || !p.Binds(name) {
			return selection{}, errForbiddenVault()
		}
		return selection{st, p, []*Vault{sp}}, nil
	}
	var bound []*Vault
	for _, g := range grants(st, p) {
		bound = append(bound, st.Vaults[g.Name])
	}
	switch {
	case len(bound) == 0:
		return selection{}, errForbiddenVault()
	case len(bound) == 1 || fanOut:
		return selection{st, p, bound}, nil
	}
	e := api.Errorf(api.CodeVaultRequired, "this key is bound to several vaults; pass one in the %s header (or the vault argument)", api.HeaderVault)
	e.Details = grants(st, p)
	return selection{}, e
}

// vaultCtx prepares ctx for a call into one vault's service.
func vaultCtx(ctx context.Context, sel selection) context.Context {
	return auth.WithCaller(ctx, sel.p.Caller())
}

// writeCtx is vaultCtx for the single vault a write goes to: it also carries
// the key's write scope there when the key is limited.
func writeCtx(ctx context.Context, sel selection) context.Context {
	ctx = vaultCtx(ctx, sel)
	if spaces, limited := sel.p.WriteScope(sel.vaults[0].Name); limited {
		ctx = auth.WithWriteScope(ctx, spaces)
	}
	return ctx
}

func call[Req, Resp any](h *Hub, ctx context.Context, req Req, fn func(service.API, context.Context, Req) (Resp, error)) (Resp, error) {
	var zero Resp
	sel, err := h.choose(ctx, false)
	if err != nil {
		return zero, err
	}
	record(ctx, sel.vaults[0].Name)
	return fn(sel.vaults[0].API, writeCtx(ctx, sel), req)
}

// Whoami describes the calling key and the vaults it is bound to.
func (h *Hub) Whoami(ctx context.Context) (api.WhoamiResponse, error) {
	st, p, err := h.current(ctx)
	if err != nil {
		return api.WhoamiResponse{}, err
	}
	return api.WhoamiResponse{User: p.User, Key: p.Key, Vaults: grants(st, p), Expires: p.Expires}, nil
}

// Describe lists the vaults bound to the context's key (fresh from the live
// configuration), or nil when the key is not valid.
func (h *Hub) Describe(ctx context.Context) []api.VaultGrant {
	st, p, err := h.current(ctx)
	if err != nil {
		return nil
	}
	return grants(st, p)
}

// Search runs on the selected vault, or on all bound vaults when the key has
// several and none is named. Merged hits sort by score (descending), vault,
// then path; limit applies after merging and total is the sum.
func (h *Hub) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	sel, err := h.choose(ctx, true)
	if err != nil {
		return api.SearchResponse{}, err
	}
	if len(sel.vaults) == 1 {
		record(ctx, sel.vaults[0].Name)
		return sel.vaults[0].API.Search(vaultCtx(ctx, sel), req)
	}
	record(ctx, FanOutLabel)
	req.Limit = service.SearchLimit(req.Limit)
	out := api.SearchResponse{Hits: []api.SearchHit{}}
	asked := 0
	for _, sp := range sel.vaults {
		// A space one vault lacks must not fail the search of the others.
		spaces, ok := sp.spacesFor(req.Spaces)
		if !ok {
			continue
		}
		asked++
		sreq := req
		sreq.Spaces = spaces
		r, err := sp.API.Search(vaultCtx(ctx, sel), sreq)
		if err != nil {
			return api.SearchResponse{}, err
		}
		for _, hit := range r.Hits {
			hit.Vault = sp.Name
			out.Hits = append(out.Hits, hit)
		}
		out.Total += r.Total
	}
	if asked == 0 { // no bound vault has the space: let a vault report it
		return sel.vaults[0].API.Search(vaultCtx(ctx, sel), req)
	}
	sort.SliceStable(out.Hits, func(i, j int) bool {
		a, b := out.Hits[i], out.Hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Vault != b.Vault {
			return a.Vault < b.Vault
		}
		return a.Path < b.Path
	})
	if len(out.Hits) > req.Limit {
		out.Hits = out.Hits[:req.Limit]
	}
	return out, nil
}

// Grep runs on the selected vault, or on all bound vaults in name order.
func (h *Hub) Grep(ctx context.Context, req api.GrepRequest) (api.GrepResponse, error) {
	sel, err := h.choose(ctx, true)
	if err != nil {
		return api.GrepResponse{}, err
	}
	if len(sel.vaults) == 1 {
		record(ctx, sel.vaults[0].Name)
		return sel.vaults[0].API.Grep(vaultCtx(ctx, sel), req)
	}
	record(ctx, FanOutLabel)
	req.Limit = service.GrepLimit(req.Limit)
	out := api.GrepResponse{Matches: []api.GrepMatch{}}
	asked := 0
	for _, sp := range sel.vaults {
		spaces, ok := sp.spacesFor(req.Spaces)
		if !ok {
			continue
		}
		asked++
		greq := req
		greq.Spaces = spaces
		r, err := sp.API.Grep(vaultCtx(ctx, sel), greq)
		if err != nil {
			return api.GrepResponse{}, err
		}
		out.Truncated = out.Truncated || r.Truncated
		for _, m := range r.Matches {
			if len(out.Matches) == req.Limit {
				out.Truncated = true
				break
			}
			m.Vault = sp.Name
			out.Matches = append(out.Matches, m)
		}
	}
	if asked == 0 {
		return sel.vaults[0].API.Grep(vaultCtx(ctx, sel), req)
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
