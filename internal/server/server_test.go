package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const testToken = "tok-alice"

// fakeSvc records which method ran and for which caller.
type fakeSvc struct {
	service.Unimplemented
	mu     sync.Mutex
	calls  []string
	caller string
	err    error
	last   any

	searchTotal int // Total of the fake search response
	grepMatches int // number of matches of the fake grep response
}

func (f *fakeSvc) record(ctx context.Context, name string, req any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	f.last = req
	if c, ok := auth.FromContext(ctx); ok {
		f.caller = c.Name
	} else {
		f.caller = ""
	}
	return f.err
}

func (f *fakeSvc) Status(ctx context.Context) (api.StatusResponse, error) {
	return api.StatusResponse{Version: "t"}, f.record(ctx, "Status", nil)
}
func (f *fakeSvc) Search(ctx context.Context, r api.SearchRequest) (api.SearchResponse, error) {
	err := f.record(ctx, "Search", r)
	if err != nil {
		return api.SearchResponse{}, err
	}
	return api.SearchResponse{Total: f.searchTotal, Hits: []api.SearchHit{}}, nil
}
func (f *fakeSvc) Grep(ctx context.Context, r api.GrepRequest) (api.GrepResponse, error) {
	err := f.record(ctx, "Grep", r)
	if err != nil {
		return api.GrepResponse{}, err
	}
	return api.GrepResponse{Matches: make([]api.GrepMatch, f.grepMatches)}, nil
}
func (f *fakeSvc) Ls(ctx context.Context, r api.LsRequest) (api.LsResponse, error) {
	return api.LsResponse{}, f.record(ctx, "Ls", r)
}
func (f *fakeSvc) Read(ctx context.Context, r api.ReadRequest) (api.ReadResponse, error) {
	return api.ReadResponse{}, f.record(ctx, "Read", r)
}
func (f *fakeSvc) Backlinks(ctx context.Context, r api.LinksRequest) (api.LinksResponse, error) {
	return api.LinksResponse{}, f.record(ctx, "Backlinks", r)
}
func (f *fakeSvc) Outlinks(ctx context.Context, r api.LinksRequest) (api.LinksResponse, error) {
	return api.LinksResponse{}, f.record(ctx, "Outlinks", r)
}
func (f *fakeSvc) Resolve(ctx context.Context, r api.ResolveRequest) (api.ResolveResponse, error) {
	return api.ResolveResponse{}, f.record(ctx, "Resolve", r)
}
func (f *fakeSvc) Tags(ctx context.Context, r api.TagsRequest) (api.TagsResponse, error) {
	return api.TagsResponse{}, f.record(ctx, "Tags", r)
}
func (f *fakeSvc) Lint(ctx context.Context, r api.LintRequest) (api.LintResponse, error) {
	return api.LintResponse{}, f.record(ctx, "Lint", r)
}
func (f *fakeSvc) Apply(ctx context.Context, r api.ApplyRequest) (api.ApplyResponse, error) {
	return api.ApplyResponse{}, f.record(ctx, "Apply", r)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// testAuth adapts a Registry to the server's Authenticator.
type testAuth struct{ r *auth.Registry }

func (a testAuth) Authenticate(token string) (auth.Principal, error) {
	return a.r.Verify(token, time.Now())
}

type harness struct {
	h    http.Handler
	svc  *fakeSvc
	clk  *clock
	opts Options
}

func newHarness(t *testing.T, mutate func(*Options)) *harness {
	t.Helper()
	svc := &fakeSvc{}
	clk := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	opts := Options{
		Auth:   testAuth{auth.NewRegistry([]auth.Entry{{User: "alice", Key: "alice", SHA256: auth.HashToken(testToken), Vaults: []string{"default"}}})},
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:    clk.Now,
		MCP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, _ := auth.FromContext(r.Context())
			_, _ = io.WriteString(w, "mcp:"+c.Name+":"+r.Method)
		}),
	}
	if mutate != nil {
		mutate(&opts)
	}
	return &harness{h: New(svc, opts), svc: svc, clk: clk, opts: opts}
}

type reqOpt func(*http.Request)

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func withHost(h string) reqOpt      { return func(r *http.Request) { r.Host = h } }
func withRemote(a string) reqOpt    { return func(r *http.Request) { r.RemoteAddr = a } }
func withToken(tok string) reqOpt   { return withHeader("Authorization", "Bearer "+tok) }

func (h *harness) do(method, path, body string, opts ...reqOpt) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "localhost:8080"
	r.RemoteAddr = "192.0.2.10:5555"
	for _, o := range opts {
		o(r)
	}
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	return w
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) api.ErrorCode {
	t.Helper()
	var b api.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Error == nil {
		t.Fatalf("response is not an error envelope: %q (%v)", w.Body.String(), err)
	}
	return b.Error.Code
}

func TestRoutesReachServiceWithCaller(t *testing.T) {
	tests := []struct {
		method, path, body, want string
	}{
		{"GET", api.PathStatus, "", "Status"},
		{"POST", api.PathSearch, `{"query":"x"}`, "Search"},
		{"POST", api.PathGrep, `{"pattern":"x"}`, "Grep"},
		{"POST", api.PathLs, `{}`, "Ls"},
		{"POST", api.PathRead, `{"paths":["a.md"]}`, "Read"},
		{"POST", api.PathBacklinks, `{"path":"a.md"}`, "Backlinks"},
		{"POST", api.PathOutlinks, `{"path":"a.md"}`, "Outlinks"},
		{"POST", api.PathResolve, `{"link":"a"}`, "Resolve"},
		{"POST", api.PathTags, `{}`, "Tags"},
		{"POST", api.PathLint, `{}`, "Lint"},
		{"POST", api.PathApply, `{"ops":[],"reason":"r"}`, "Apply"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			h := newHarness(t, nil)
			w := h.do(tc.method, tc.path, tc.body, withToken(testToken))
			if w.Code != 200 {
				t.Fatalf("status = %d, body %s", w.Code, w.Body)
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("content-type = %q", got)
			}
			if len(h.svc.calls) != 1 || h.svc.calls[0] != tc.want {
				t.Errorf("calls = %v, want [%s]", h.svc.calls, tc.want)
			}
			if h.svc.caller != "alice" {
				t.Errorf("caller in context = %q, want alice", h.svc.caller)
			}
		})
	}
}

func TestRequestBodyIsDecodedIntoTypedRequest(t *testing.T) {
	h := newHarness(t, nil)
	h.do("POST", api.PathSearch, `{"query":"tomato","limit":3,"spaces":["mine"]}`, withToken(testToken))
	got, ok := h.svc.last.(api.SearchRequest)
	if !ok || got.Query != "tomato" || got.Limit != 3 || len(got.Spaces) != 1 {
		t.Fatalf("decoded request = %#v", h.svc.last)
	}
}

func TestMCPMountedBehindAuth(t *testing.T) {
	h := newHarness(t, nil)
	if w := h.do("POST", api.PathMCP, "{}"); w.Code != 401 {
		t.Fatalf("no token: status = %d", w.Code)
	}
	for _, m := range []string{"GET", "POST", "DELETE"} {
		w := h.do(m, api.PathMCP, "", withToken(testToken))
		if w.Code != 200 || w.Body.String() != "mcp:alice:"+m {
			t.Errorf("%s /mcp = %d %q", m, w.Code, w.Body)
		}
	}
	h = newHarness(t, func(o *Options) { o.MCP = nil })
	if w := h.do("POST", api.PathMCP, "{}", withToken(testToken)); w.Code != 404 {
		t.Errorf("without MCP handler: status = %d, want 404", w.Code)
	}
}

func TestAuthRejectsMissingAndInvalidTokens(t *testing.T) {
	tests := []struct {
		name string
		opts []reqOpt
	}{
		{"missing", nil},
		{"wrong token", []reqOpt{withToken("nope")}},
		{"wrong scheme", []reqOpt{withHeader("Authorization", "Basic "+testToken)}},
		{"empty bearer", []reqOpt{withHeader("Authorization", "Bearer ")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			w := h.do("POST", api.PathSearch, `{"query":"x"}`, tc.opts...)
			if w.Code != 401 || errCode(t, w) != api.CodeUnauthorized {
				t.Fatalf("status = %d body %s", w.Code, w.Body)
			}
			if len(h.svc.calls) != 0 {
				t.Errorf("service called without authentication: %v", h.svc.calls)
			}
		})
	}
}

func TestAuthFailuresAreRateLimitedPerClientAndRecover(t *testing.T) {
	h := newHarness(t, nil)
	bad := func(remote string) int {
		return h.do("POST", api.PathSearch, `{"query":"x"}`, withToken("nope"), withRemote(remote)).Code
	}
	for i := 1; i <= 10; i++ {
		if c := bad("192.0.2.1:1"); c != 401 {
			t.Fatalf("failure %d: status = %d, want 401", i, c)
		}
	}
	if c := bad("192.0.2.1:2"); c != 429 {
		t.Fatalf("11th failure: status = %d, want 429", c)
	}
	// A blocked address keeps getting 429 for failed attempts on a new port.
	w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken("nope"), withRemote("192.0.2.1:3"))
	if w.Code != 429 || errCode(t, w) != api.CodeRateLimited || w.Header().Get("Retry-After") == "" {
		t.Fatalf("blocked client: status = %d body %s", w.Code, w.Body)
	}
	// A valid key always passes, so a blocked address cannot lock out real clients.
	if w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken), withRemote("192.0.2.1:3")); w.Code != 200 {
		t.Fatalf("valid key from blocked address: status = %d, want 200", w.Code)
	}
	// Other clients are unaffected.
	if w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken), withRemote("192.0.2.2:1")); w.Code != 200 {
		t.Fatalf("other client: status = %d", w.Code)
	}
	h.clk.Advance(59 * time.Second)
	if c := bad("192.0.2.1:4"); c != 429 {
		t.Fatalf("inside the window: status = %d, want 429", c)
	}
	h.clk.Advance(2 * time.Second)
	if w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken), withRemote("192.0.2.1:5")); w.Code != 200 {
		t.Fatalf("after the window: status = %d, want 200", w.Code)
	}
}

func TestSuccessfulRequestsDoNotCountTowardsTheLimit(t *testing.T) {
	h := newHarness(t, nil)
	for i := 0; i < 50; i++ {
		if w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken)); w.Code != 200 {
			t.Fatalf("request %d: status = %d", i, w.Code)
		}
	}
	for i := 0; i < 5; i++ {
		h.do("POST", api.PathSearch, `{}`, withToken("nope"))
	}
	if w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken)); w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestOldFailuresExpire(t *testing.T) {
	h := newHarness(t, nil)
	for i := 0; i < 10; i++ {
		h.do("POST", api.PathSearch, `{}`, withToken("nope"))
	}
	h.clk.Advance(61 * time.Second)
	if c := h.do("POST", api.PathSearch, `{}`, withToken("nope")).Code; c != 401 {
		t.Fatalf("status = %d, want 401: failures older than the window must not count", c)
	}
}

func TestHostCheck(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		host    string
		path    string
		want    int
	}{
		{"nil list accepts localhost", nil, "localhost:8080", api.PathStatus, 200},
		{"nil list accepts any host", nil, "evil.example", api.PathStatus, 200},
		{"nil list accepts any host with port", nil, "evil.example:8080", api.PathStatus, 200},
		{"empty list accepts any host", []string{}, "notes.example", api.PathStatus, 200},
		{"list match ignores port", []string{"notes.example"}, "notes.example:9000", api.PathStatus, 200},
		{"list entry with port", []string{"notes.example:8080"}, "notes.example:9000", api.PathStatus, 200},
		{"list match case", []string{"Notes.Example"}, "notes.EXAMPLE", api.PathStatus, 200},
		{"list excludes localhost", []string{"notes.example"}, "localhost", api.PathStatus, 403},
		{"star allows any", []string{"*"}, "anything.test", api.PathStatus, 200},
		{"list rejects foreign", []string{"notes.example"}, "evil.example:8080", api.PathStatus, 403},
		{"healthz exempt", []string{"notes.example"}, "evil.example", api.PathHealthz, 200},
		{"readyz exempt", []string{"notes.example"}, "evil.example", api.PathReadyz, 200},
		{"healthz without list", nil, "evil.example", api.PathHealthz, 200},
		{"readyz without list", nil, "evil.example", api.PathReadyz, 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(o *Options) { o.AllowedHosts = tc.allowed })
			w := h.do("GET", tc.path, "", withHost(tc.host), withToken(testToken))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", w.Code, tc.want, w.Body)
			}
			if tc.want == 403 && errCode(t, w) != api.CodeForbidden {
				t.Errorf("error code = %s", errCode(t, w))
			}
		})
	}
}

func TestOriginCheck(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		origin  string
		want    int
	}{
		{"no origin header", nil, "", 200},
		{"nil list accepts any origin", nil, "https://evil.example", 200},
		{"empty list accepts any origin", []string{}, "https://evil.example", 200},
		{"listed origin", []string{"https://notes.example"}, "https://notes.example", 200},
		{"listed origin case and slash", []string{"https://Notes.example/"}, "https://notes.EXAMPLE", 200},
		{"other origin", []string{"https://notes.example"}, "https://evil.example", 403},
		{"star", []string{"*"}, "https://anything.test", 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(o *Options) { o.AllowedOrigins = tc.allowed })
			var opts []reqOpt
			opts = append(opts, withToken(testToken))
			if tc.origin != "" {
				opts = append(opts, withHeader("Origin", tc.origin))
			}
			if w := h.do("GET", api.PathStatus, "", opts...); w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
}

func TestBodyLimitAndStrictJSON(t *testing.T) {
	huge := `{"query":"` + strings.Repeat("a", MaxBodyBytes) + `"}`
	tests := []struct {
		name string
		body string
		want int
		code api.ErrorCode
	}{
		{"too large", huge, 413, api.CodeTooLarge},
		{"unknown field", `{"query":"x","bogus":1}`, 400, api.CodeBadRequest},
		{"wrong type", `{"query":5}`, 400, api.CodeBadRequest},
		{"malformed", `{"query":`, 400, api.CodeBadRequest},
		{"trailing value", `{"query":"x"}{"query":"y"}`, 400, api.CodeBadRequest},
		{"trailing garbage", `{"query":"x"} nope`, 400, api.CodeBadRequest},
		{"trailing whitespace ok", "{\"query\":\"x\"}\n\n", 200, ""},
		{"empty body is an empty request", ``, 200, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			w := h.do("POST", api.PathSearch, tc.body, withToken(testToken))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (%.200s)", w.Code, tc.want, w.Body)
			}
			if tc.code != "" && errCode(t, w) != tc.code {
				t.Errorf("code = %s, want %s", errCode(t, w), tc.code)
			}
			if tc.want != 200 && len(h.svc.calls) != 0 {
				t.Error("service must not run for a rejected body")
			}
		})
	}
}

func TestServiceErrorsMapToStatusAndEnvelope(t *testing.T) {
	tests := []struct {
		err  error
		want int
		code api.ErrorCode
	}{
		{api.Errorf(api.CodeBadRequest, "x"), 400, api.CodeBadRequest},
		{api.Errorf(api.CodeForbidden, "x"), 403, api.CodeForbidden},
		{api.Errorf(api.CodeReadOnly, "x"), 403, api.CodeReadOnly},
		{api.Errorf(api.CodeNotFound, "x"), 404, api.CodeNotFound},
		{api.Errorf(api.CodeConflict, "x"), 409, api.CodeConflict},
		{api.Errorf(api.CodeNotReady, "x"), 503, api.CodeNotReady},
		{api.Errorf(api.CodeInternal, "x"), 500, api.CodeInternal},
		{io.ErrUnexpectedEOF, 500, api.CodeInternal},
	}
	for _, tc := range tests {
		t.Run(string(tc.code)+"/"+http.StatusText(tc.want), func(t *testing.T) {
			h := newHarness(t, nil)
			h.svc.err = tc.err
			w := h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken))
			if w.Code != tc.want || errCode(t, w) != tc.code {
				t.Fatalf("status = %d code = %s, want %d %s", w.Code, errCode(t, w), tc.want, tc.code)
			}
			if strings.Contains(w.Body.String(), "unexpected EOF") {
				t.Error("internal error text leaked to the client")
			}
		})
	}
}

func TestErrorDetailsAreKept(t *testing.T) {
	h := newHarness(t, nil)
	e := api.Errorf(api.CodeBadRequest, "ambiguous")
	e.Details = map[string]any{"candidates": []string{"a.md", "b.md"}}
	h.svc.err = e
	w := h.do("POST", api.PathRead, `{"paths":["x"]}`, withToken(testToken))
	if !strings.Contains(w.Body.String(), `"candidates":["a.md","b.md"]`) {
		t.Fatalf("body = %s", w.Body)
	}
}

func TestUnknownRouteAndWrongMethod(t *testing.T) {
	h := newHarness(t, nil)
	w := h.do("GET", "/nope", "", withToken(testToken))
	if w.Code != 404 || errCode(t, w) != api.CodeNotFound {
		t.Errorf("unknown route: %d %s", w.Code, w.Body)
	}
	w = h.do("GET", api.PathSearch, "", withToken(testToken))
	if w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET on a POST route: %d allow=%q", w.Code, w.Header().Get("Allow"))
	}
	w = h.do("POST", api.PathStatus, "{}", withToken(testToken))
	if w.Code != 405 {
		t.Errorf("POST on status: %d", w.Code)
	}
}

func TestHealthEndpoints(t *testing.T) {
	ready, reason := true, ""
	h := newHarness(t, func(o *Options) {
		o.Ready = func() (bool, string) { return ready, reason }
	})
	if w := h.do("GET", api.PathHealthz, ""); w.Code != 200 {
		t.Errorf("healthz = %d", w.Code)
	}
	if w := h.do("GET", api.PathReadyz, ""); w.Code != 200 {
		t.Errorf("readyz ready = %d", w.Code)
	}
	ready, reason = false, "index not built"
	w := h.do("GET", api.PathReadyz, "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "index not built") {
		t.Errorf("readyz not ready = %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", api.PathHealthz, ""); w.Code != 200 {
		t.Errorf("healthz must stay 200 while not ready, got %d", w.Code)
	}
}

func TestMetricsExposeRequestCounters(t *testing.T) {
	m := metrics.New()
	h := newHarness(t, func(o *Options) { o.Metrics = m })
	h.do("POST", api.PathSearch, `{"query":"x"}`, withToken(testToken))
	h.do("POST", api.PathSearch, `{"query":"x"}`, withToken("nope"))
	// /metrics is not served on the API port; the app mounts the handler on
	// its own listener.
	if w := h.do("GET", api.PathMetrics, ""); w.Code != 404 {
		t.Errorf("API port serves /metrics: %d", w.Code)
	}
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", api.PathMetrics, nil))
	body := w.Body.String()
	for _, want := range []string{
		`obs_srv_requests_total{caller="alice",code="200",op="search",vault="-"} 1`,
		`obs_srv_requests_total{caller="-",code="401",op="search",vault="-"} 1`,
		`obs_srv_request_duration_seconds_bucket{op="search"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output lacks %q", want)
		}
	}
}

func TestAccessLogHasNoSecrets(t *testing.T) {
	var buf strings.Builder
	h := newHarness(t, func(o *Options) { o.Logger = slog.New(slog.NewJSONHandler(&buf, nil)) })
	h.do("POST", api.PathSearch, `{"query":"visible-query","where":{"k":"super-secret-body"}}`, withToken(testToken), withHeader("X-Request-Id", "req-1"))
	line := buf.String()
	for _, want := range []string{`"id":"req-1"`, `"user":"alice"`, `"op":"search"`, `"status":200`, `"duration_ms"`, `"query":"visible-query"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %s: %s", want, line)
		}
	}
	for _, secret := range []string{"super-secret-body", testToken} {
		if strings.Contains(line, secret) {
			t.Errorf("log leaks %q", secret)
		}
	}
}

func TestRequestIDIsGeneratedAndForgedOnesAreReplaced(t *testing.T) {
	h := newHarness(t, nil)
	w := h.do("GET", api.PathHealthz, "")
	if len(w.Header().Get("X-Request-Id")) != 16 {
		t.Errorf("generated id = %q", w.Header().Get("X-Request-Id"))
	}
	w = h.do("GET", api.PathHealthz, "", withHeader("X-Request-Id", "bad id\"{}"))
	if id := w.Header().Get("X-Request-Id"); id == "bad id\"{}" || len(id) != 16 {
		t.Errorf("unsafe id was kept: %q", id)
	}
}

func TestHandlerPanicBecomesInternalError(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.MCP = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	})
	w := h.do("POST", api.PathMCP, "{}", withToken(testToken))
	if w.Code != 500 || errCode(t, w) != api.CodeInternal {
		t.Fatalf("status = %d body %s", w.Code, w.Body)
	}
}
