package mcpsrv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// fakeService records the caller seen by each call and the last request.
type fakeService struct {
	service.Unimplemented
	mu      sync.Mutex
	callers []string
	search  api.SearchRequest
	apply   api.ApplyRequest
	err     error
}

var _ service.API = (*fakeService)(nil)

func (f *fakeService) note(ctx context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, _ := auth.FromContext(ctx)
	f.callers = append(f.callers, c.Name)
}

func (f *fakeService) Status(ctx context.Context) (api.StatusResponse, error) {
	f.note(ctx)
	c, _ := auth.FromContext(ctx)
	return api.StatusResponse{Version: "test", Caller: c.Name}, f.err
}

func (f *fakeService) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	f.note(ctx)
	f.mu.Lock()
	f.search = req
	f.mu.Unlock()
	if f.err != nil {
		return api.SearchResponse{}, f.err
	}
	return api.SearchResponse{Total: 1, Hits: []api.SearchHit{{NoteMeta: api.NoteMeta{Path: "garden/tomatoes.md", Space: "notes", SHA256: "abc"}, Score: 2, Snippet: "plant early"}}}, nil
}

func (f *fakeService) Apply(ctx context.Context, req api.ApplyRequest) (api.ApplyResponse, error) {
	f.note(ctx)
	f.mu.Lock()
	f.apply = req
	f.mu.Unlock()
	if f.err != nil {
		return api.ApplyResponse{}, f.err
	}
	return api.ApplyResponse{Commit: "c0ffee", Results: []api.OpResult{{Op: "write", Path: "a.md", SHA256: "n1"}}}, nil
}

// The remaining operations return empty responses; they exist to prove the
// tools are wired, not to test the service.
func (f *fakeService) Grep(ctx context.Context, _ api.GrepRequest) (api.GrepResponse, error) {
	f.note(ctx)
	return api.GrepResponse{}, f.err
}
func (f *fakeService) Ls(ctx context.Context, _ api.LsRequest) (api.LsResponse, error) {
	f.note(ctx)
	return api.LsResponse{}, f.err
}
func (f *fakeService) Read(ctx context.Context, _ api.ReadRequest) (api.ReadResponse, error) {
	f.note(ctx)
	return api.ReadResponse{}, f.err
}
func (f *fakeService) Backlinks(ctx context.Context, _ api.LinksRequest) (api.LinksResponse, error) {
	f.note(ctx)
	return api.LinksResponse{}, f.err
}
func (f *fakeService) Outlinks(ctx context.Context, _ api.LinksRequest) (api.LinksResponse, error) {
	f.note(ctx)
	return api.LinksResponse{}, f.err
}
func (f *fakeService) Resolve(ctx context.Context, _ api.ResolveRequest) (api.ResolveResponse, error) {
	f.note(ctx)
	return api.ResolveResponse{}, f.err
}
func (f *fakeService) Tags(ctx context.Context, _ api.TagsRequest) (api.TagsResponse, error) {
	f.note(ctx)
	return api.TagsResponse{}, f.err
}
func (f *fakeService) Lint(ctx context.Context, _ api.LintRequest) (api.LintResponse, error) {
	f.note(ctx)
	return api.LintResponse{}, f.err
}

// authMiddleware stands in for the HTTP server's bearer auth: it verifies the
// token and stores the caller in the request context.
func authMiddleware(v *auth.Registry, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		pr, err := v.Verify(tok, time.Now())
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithCaller(r.Context(), pr.Caller())))
	})
}

type tokenTransport struct{ token string }

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(r)
}

type testEnv struct {
	url string
	svc *fakeService
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	svc := &fakeService{}
	v := auth.NewRegistry([]auth.Entry{
		{User: "alice", Key: "alice", SHA256: auth.HashToken("tok-alice"), Vaults: []string{"default"}},
		{User: "bob", Key: "bob", SHA256: auth.HashToken("tok-bob"), Vaults: []string{"default"}},
	})
	srv := httptest.NewServer(authMiddleware(v, NewHandler(svc, "9.9.9")))
	t.Cleanup(srv.Close)
	return &testEnv{url: srv.URL, svc: svc}
}

func (e *testEnv) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   e.url,
		HTTPClient: &http.Client{Transport: tokenTransport{token}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func call(t *testing.T, s *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: protocol error: %v", name, err)
	}
	return res
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("no content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] is %T", res.Content[0])
	}
	return tc.Text
}

func TestListToolsExposesAllOperations(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-alice")
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		got[tl.Name] = tl
	}
	for _, name := range []string{"obs_status", "obs_search", "obs_grep", "obs_ls", "obs_read", "obs_backlinks", "obs_outlinks", "obs_resolve", "obs_tags", "obs_lint", "obs_apply", "obs_outline", "obs_aliases", "obs_orphans", "obs_deadends", "obs_folders", "obs_properties", "obs_tasks", "obs_history", "obs_history_read", "obs_history_diff", "obs_wordcount", "obs_templates", "obs_template_read", "obs_daily", "obs_bases", "obs_base_views", "obs_base_query"} {
		tl, ok := got[name]
		if !ok {
			t.Errorf("missing tool %s", name)
			continue
		}
		if tl.Description == "" {
			t.Errorf("%s has no description", name)
		}
	}
	if len(got) != 28 {
		t.Errorf("got %d tools, want 28", len(got))
	}
	if a := got["obs_search"].Annotations; a == nil || !a.ReadOnlyHint {
		t.Error("obs_search should be marked read-only")
	}
	if a := got["obs_apply"].Annotations; a == nil || a.ReadOnlyHint {
		t.Error("obs_apply must not be marked read-only")
	}
	schema, _ := json.Marshal(got["obs_search"].InputSchema)
	if !strings.Contains(string(schema), "search terms") {
		t.Errorf("obs_search schema lacks descriptions: %s", schema)
	}
}

func TestSearchToolReturnsStructuredAndTextContent(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-alice")
	res := call(t, sess, "obs_search", map[string]any{"query": "tomato", "limit": 3, "spaces": []string{"notes"}, "tags": []string{"garden"}, "where": map[string]string{"kind": "guide"}})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(t, res))
	}
	var fromText api.SearchResponse
	if err := json.Unmarshal([]byte(textOf(t, res)), &fromText); err != nil || fromText.Total != 1 {
		t.Fatalf("text block is not the response JSON: %v %q", err, textOf(t, res))
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var structured api.SearchResponse
	if err := json.Unmarshal(raw, &structured); err != nil || len(structured.Hits) != 1 || structured.Hits[0].Path != "garden/tomatoes.md" {
		t.Fatalf("structured content wrong: %v %s", err, raw)
	}
	want := api.SearchRequest{Query: "tomato", Limit: 3, Spaces: []string{"notes"}, Tags: []string{"garden"}, Where: map[string]string{"kind": "guide"}}
	if got := e.svc.search; got.Query != want.Query || got.Limit != want.Limit || got.Spaces[0] != "notes" || got.Tags[0] != "garden" || got.Where["kind"] != "guide" {
		t.Errorf("service got %+v, want %+v", got, want)
	}
}

func TestApplyToolConvertsOps(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-alice")
	res := call(t, sess, "obs_apply", map[string]any{
		"reason": "add note and index",
		"flags":  map[string]bool{"allow_mine": true},
		"ops": []map[string]any{
			{"op": "write", "path": "a.md", "sha256": "", "content": "# A\n"},
			{"op": "edit", "path": "index.md", "sha256": "h1", "old": "x", "new": "y"},
			{"op": "append", "path": "log.md", "text": "- a", "heading": "Log"},
			{"op": "rm", "path": "old.md", "sha256": "h2", "force": true},
			{"op": "mv", "path": "m.md", "to": "n.md", "sha256": "h3"},
		},
	})
	if res.IsError {
		t.Fatalf("tool error: %s", textOf(t, res))
	}
	got := e.svc.apply
	if got.Reason != "add note and index" || !got.Flags["allow_mine"] || len(got.Ops) != 5 {
		t.Fatalf("apply request = %+v", got)
	}
	if got.Ops[0].SHA256 == nil || *got.Ops[0].SHA256 != "" {
		t.Errorf("explicit empty sha256 must survive as non-nil empty string, got %v", got.Ops[0].SHA256)
	}
	if got.Ops[1].SHA256 == nil || *got.Ops[1].SHA256 != "h1" || got.Ops[1].Old != "x" || got.Ops[1].New != "y" {
		t.Errorf("edit op = %+v", got.Ops[1])
	}
	if got.Ops[2].Heading != "Log" || got.Ops[2].SHA256 != nil {
		t.Errorf("append op = %+v", got.Ops[2])
	}
	if !got.Ops[3].Force || got.Ops[4].To != "n.md" {
		t.Errorf("rm/mv ops = %+v %+v", got.Ops[3], got.Ops[4])
	}
	if !strings.Contains(textOf(t, res), "c0ffee") {
		t.Errorf("result text lacks commit: %s", textOf(t, res))
	}
}

func TestServiceErrorsBecomeToolErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"conflict", api.Errorf(api.CodeConflict, "sha256 mismatch for a.md"), "conflict: sha256 mismatch for a.md"},
		{"forbidden", api.Errorf(api.CodeForbidden, "space is read-only"), "forbidden: space is read-only"},
		{"plain error", context.DeadlineExceeded, "internal: context deadline exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.svc.err = tt.err
			sess := e.connect(t, "tok-alice")
			for _, tool := range []struct {
				name string
				args any
			}{
				{"obs_apply", map[string]any{"reason": "r", "ops": []map[string]any{{"op": "rm", "path": "a.md"}}}},
				{"obs_search", map[string]any{"query": "x"}},
				{"obs_status", map[string]any{}},
			} {
				res := call(t, sess, tool.name, tool.args)
				if !res.IsError {
					t.Fatalf("%s: expected tool error result", tool.name)
				}
				if got := textOf(t, res); !strings.Contains(got, tt.want) {
					t.Errorf("%s: error text %q does not contain %q", tool.name, got, tt.want)
				}
			}
		})
	}
}

func TestInvalidArgumentsAreToolErrors(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-alice")
	res := call(t, sess, "obs_search", map[string]any{"limit": "many"})
	if !res.IsError {
		t.Fatal("expected tool error for invalid arguments")
	}
	if len(e.svc.callers) != 0 {
		t.Error("service must not be called for invalid arguments")
	}
}

func TestEveryToolIsWired(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-alice")
	calls := map[string]any{
		"obs_status":    map[string]any{},
		"obs_grep":      map[string]any{"pattern": "x"},
		"obs_ls":        map[string]any{},
		"obs_read":      map[string]any{"paths": []string{"a.md"}},
		"obs_backlinks": map[string]any{"path": "a.md"},
		"obs_outlinks":  map[string]any{"path": "a.md"},
		"obs_resolve":   map[string]any{"link": "a"},
		"obs_tags":      map[string]any{},
		"obs_lint":      map[string]any{},
	}
	for name, args := range calls {
		res := call(t, sess, name, args)
		if res.IsError {
			t.Errorf("%s: %s", name, textOf(t, res))
		}
	}
	if len(e.svc.callers) != len(calls) {
		t.Errorf("service saw %d calls, want %d", len(e.svc.callers), len(calls))
	}
}

func TestCallerReachesToolHandlers(t *testing.T) {
	e := newTestEnv(t)
	alice := e.connect(t, "tok-alice")
	bob := e.connect(t, "tok-bob")

	// Interleave calls on two long-lived sessions: each must carry its own
	// caller, not the one that opened the other session.
	order := []struct {
		sess *mcp.ClientSession
		want string
	}{{alice, "alice"}, {bob, "bob"}, {alice, "alice"}, {bob, "bob"}, {bob, "bob"}}
	for i, step := range order {
		res := call(t, step.sess, "obs_status", map[string]any{})
		if res.IsError {
			t.Fatalf("step %d: %s", i, textOf(t, res))
		}
		var st api.StatusResponse
		if err := json.Unmarshal([]byte(textOf(t, res)), &st); err != nil {
			t.Fatal(err)
		}
		if st.Caller != step.want {
			t.Errorf("step %d: service saw caller %q, want %q", i, st.Caller, step.want)
		}
	}
	want := []string{"alice", "bob", "alice", "bob", "bob"}
	if strings.Join(e.svc.callers, ",") != strings.Join(want, ",") {
		t.Errorf("callers = %v, want %v", e.svc.callers, want)
	}
}

func TestWriteCallerIsRecorded(t *testing.T) {
	e := newTestEnv(t)
	sess := e.connect(t, "tok-bob")
	call(t, sess, "obs_apply", map[string]any{"reason": "r", "ops": []map[string]any{{"op": "write", "path": "a.md", "sha256": "", "content": "x"}}})
	if len(e.svc.callers) != 1 || e.svc.callers[0] != "bob" {
		t.Fatalf("callers = %v", e.svc.callers)
	}
}

func TestSessionCannotBeUsedByAnotherCaller(t *testing.T) {
	e := newTestEnv(t)
	alice := e.connect(t, "tok-alice")
	sid := alice.ID()
	if sid == "" {
		t.Skip("server did not assign a session id")
	}
	body := `{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"obs_status","arguments":{}}}`
	req, _ := http.NewRequest(http.MethodPost, e.url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", sid)
	req.Header.Set("Authorization", "Bearer tok-bob")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a session owned by another caller", resp.StatusCode)
	}
	if len(e.svc.callers) != 0 {
		t.Errorf("service must not be called: %v", e.svc.callers)
	}
}

func TestRequestWithoutCallerIsRejected(t *testing.T) {
	svc := &fakeService{}
	// Mounted without the auth middleware: no caller in the context.
	srv := httptest.NewServer(NewHandler(svc, "x"))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer anything")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
}

func TestErrorDetailsAreIncludedInToolErrors(t *testing.T) {
	e := newTestEnv(t)
	e.svc.err = &api.Error{Code: api.CodeConflict, Message: "note has backlinks", Details: map[string]any{"backlinks": []string{"garden/index.md"}}}
	sess := e.connect(t, "tok-alice")
	res := call(t, sess, "obs_apply", map[string]any{"reason": "r", "ops": []map[string]any{{"op": "rm", "path": "a.md", "sha256": "h"}}})
	if !res.IsError {
		t.Fatal("expected tool error")
	}
	got := textOf(t, res)
	for _, want := range []string{"conflict: note has backlinks", `details: {"backlinks":["garden/index.md"]}`} {
		if !strings.Contains(got, want) {
			t.Errorf("error text %q missing %q", got, want)
		}
	}
}

func TestServerCacheSharesByInstructions(t *testing.T) {
	c := &serverCache{m: map[string]*mcp.Server{}}
	builds := 0
	build := func() *mcp.Server { builds++; return newServer(&fakeService{}, "x", "i") }
	a, b := c.get("one", build), c.get("one", build)
	if a != b || builds != 1 {
		t.Errorf("same instructions rebuilt the server (%d builds)", builds)
	}
	if c.get("two", build) == a || builds != 2 {
		t.Error("different instructions must get their own server")
	}
	for i := 0; i < maxCachedServers+5; i++ {
		c.get(fmt.Sprint("k", i), build)
	}
	if len(c.m) > maxCachedServers {
		t.Errorf("cache grew to %d", len(c.m))
	}
}
