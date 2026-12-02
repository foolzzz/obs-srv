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

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foolzzz/obs-srv/internal/mcpsrv"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// syncBuf is a log sink that tolerates the concurrent writes of a live server.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// requestLines returns the decoded "request" log lines.
func (s *syncBuf) requestLines(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad log line %q: %v", l, err)
		}
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

func metricsText(m *metrics.Metrics) string {
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", api.PathMetrics, nil))
	return w.Body.String()
}

func TestSearchRequestsLogResultsAndQueryAndCountOutcome(t *testing.T) {
	tests := []struct {
		name        string
		path, body  string
		total       int
		matches     int
		svcErr      error
		wantOp      string
		wantResults float64
		wantQuery   string
		wantMetric  string // series expected, "" for none
	}{
		{name: "search with hits", path: api.PathSearch, body: `{"query":"tomato soup"}`, total: 30, wantOp: "search", wantResults: 30, wantQuery: "tomato soup",
			wantMetric: `obs_srv_search_total{caller="alice",op="search",outcome="hit"} 1`},
		{name: "search without hits", path: api.PathSearch, body: `{"query":"nothing here"}`, wantOp: "search", wantResults: 0, wantQuery: "nothing here",
			wantMetric: `obs_srv_search_total{caller="alice",op="search",outcome="empty"} 1`},
		{name: "obsidian mode", path: api.PathSearch, body: `{"mode":"obsidian","query":"tag:#garden -file:draft"}`, total: 4, wantOp: "search", wantResults: 4, wantQuery: "tag:#garden -file:draft",
			wantMetric: `obs_srv_search_total{caller="alice",op="search",outcome="hit"} 1`},
		{name: "grep with matches", path: api.PathGrep, body: `{"pattern":"TODO\\b"}`, matches: 3, wantOp: "grep", wantResults: 3, wantQuery: `TODO\b`,
			wantMetric: `obs_srv_search_total{caller="alice",op="grep",outcome="hit"} 1`},
		{name: "grep without matches", path: api.PathGrep, body: `{"pattern":"zzz"}`, wantOp: "grep", wantResults: 0, wantQuery: "zzz",
			wantMetric: `obs_srv_search_total{caller="alice",op="grep",outcome="empty"} 1`},
		{name: "failed search is not counted", path: api.PathSearch, body: `{"query":"x"}`, svcErr: api.Errorf(api.CodeBadRequest, "bad"), wantOp: "search", wantResults: -1},
		{name: "invalid body is not counted", path: api.PathSearch, body: `{"query":`, wantOp: "search", wantResults: -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf syncBuf
			m := metrics.New()
			h := newHarness(t, func(o *Options) {
				o.Metrics = m
				o.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
			})
			h.svc.searchTotal, h.svc.grepMatches, h.svc.err = tc.total, tc.matches, tc.svcErr
			h.do("POST", tc.path, tc.body, withToken(testToken))

			lines := buf.requestLines(t)
			if len(lines) != 1 {
				t.Fatalf("got %d request lines, want 1", len(lines))
			}
			l := lines[0]
			if l["op"] != tc.wantOp {
				t.Errorf("op = %v, want %s", l["op"], tc.wantOp)
			}
			if tc.wantResults < 0 {
				if _, ok := l["results"]; ok {
					t.Errorf("failed request logs results: %v", l)
				}
				if _, ok := l["query"]; ok {
					t.Errorf("failed request logs query: %v", l)
				}
				if strings.Contains(metricsText(m), "obs_srv_search_total{") {
					t.Errorf("failed search was counted:\n%s", metricsText(m))
				}
				return
			}
			if l["results"] != tc.wantResults || l["query"] != tc.wantQuery {
				t.Errorf("results/query = %v/%v, want %v/%q", l["results"], l["query"], tc.wantResults, tc.wantQuery)
			}
			if body := metricsText(m); !strings.Contains(body, tc.wantMetric) {
				t.Errorf("metrics lack %q:\n%s", tc.wantMetric, body)
			}
		})
	}
}

func TestNonSearchRequestHasNoResultsOrQuery(t *testing.T) {
	var buf syncBuf
	m := metrics.New()
	h := newHarness(t, func(o *Options) {
		o.Metrics = m
		o.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	})
	h.do("POST", api.PathLs, `{}`, withToken(testToken))
	h.do("GET", api.PathHealthz, "")
	lines := buf.requestLines(t)
	if len(lines) != 2 {
		t.Fatalf("got %d request lines, want 2", len(lines))
	}
	for _, l := range lines {
		if _, ok := l["results"]; ok {
			t.Errorf("%v: unexpected results field", l)
		}
		if _, ok := l["query"]; ok {
			t.Errorf("%v: unexpected query field", l)
		}
	}
	if strings.Contains(metricsText(m), "obs_srv_search_total{") {
		t.Error("non-search request was counted as a search")
	}
}

// mcpHarness serves the real MCP handler behind the observing middleware.
func mcpHarness(t *testing.T) (*harness, *syncBuf, *metrics.Metrics, *httptest.Server) {
	t.Helper()
	var buf syncBuf
	m := metrics.New()
	h := newHarness(t, func(o *Options) {
		o.Metrics = m
		o.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	})
	h.svc.searchTotal, h.svc.grepMatches = 7, 2
	// Rebuild with the real MCP handler, which calls the harness's fake service.
	h.h = New(h.svc, Options{
		Auth: h.opts.Auth, Metrics: m, Logger: slog.New(slog.NewJSONHandler(&buf, nil)), Now: h.clk.Now,
		MCP: mcpsrv.NewHandler(h.svc, "test"),
	})
	srv := httptest.NewServer(h.h)
	t.Cleanup(srv.Close)
	return h, &buf, m, srv
}

type bearer struct{ tok string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCPSearchToolCallsAreLoggedAndCountedPerCall(t *testing.T) {
	h, buf, m, srv := mcpHarness(t)
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL + api.PathMCP, HTTPClient: &http.Client{Transport: bearer{testToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	callTool := func(name string, args map[string]any) {
		t.Helper()
		if _, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args}); err != nil {
			t.Fatal(err)
		}
	}
	callTool("obs_search", map[string]any{"query": "tomato"})
	callTool("obs_grep", map[string]any{"pattern": "TODO"})
	h.svc.mu.Lock()
	h.svc.err = api.Errorf(api.CodeBadRequest, "bad")
	h.svc.mu.Unlock()
	callTool("obs_search", map[string]any{"query": "failing"}) // tool error: not counted

	found := map[string]map[string]any{}
	for _, l := range buf.requestLines(t) {
		if q, ok := l["query"].(string); ok {
			found[q] = l
		}
	}
	if l := found["tomato"]; l == nil || l["op"] != "search" || l["results"] != 7.0 {
		t.Errorf("search tool line = %v", l)
	}
	if l := found["TODO"]; l == nil || l["op"] != "grep" || l["results"] != 2.0 {
		t.Errorf("grep tool line = %v", l)
	}
	if found["failing"] != nil {
		t.Errorf("failed tool call was logged as a search: %v", found["failing"])
	}
	body := metricsText(m)
	for _, want := range []string{
		`obs_srv_search_total{caller="alice",op="search",outcome="hit"} 1`,
		`obs_srv_search_total{caller="alice",op="grep",outcome="hit"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
}

func TestMCPBatchCountsEveryToolCall(t *testing.T) {
	_, buf, m, srv := mcpHarness(t)
	post := func(proto, session, body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+api.PathMCP, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if proto != "" {
			req.Header.Set("MCP-Protocol-Version", proto)
		}
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	const proto = "2025-03-26" // the last version that allows JSON-RPC batches
	resp, _ := post("", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+proto+`","capabilities":{},"clientInfo":{"name":"c","version":"0"}}}`)
	sid := resp.Header.Get("Mcp-Session-Id")
	post(proto, sid, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	resp, out := post(proto, sid, `[`+
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"obs_search","arguments":{"query":"one"}}},`+
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"obs_grep","arguments":{"pattern":"two"}}}]`)
	if resp.StatusCode != 200 || !strings.Contains(out, `"id":3`) {
		t.Fatalf("batch not served: %d %s", resp.StatusCode, out)
	}
	queries := map[string]bool{}
	for _, l := range buf.requestLines(t) {
		if q, ok := l["query"].(string); ok {
			queries[q] = true
		}
	}
	if !queries["one"] || !queries["two"] {
		t.Errorf("batch tool calls logged: %v", queries)
	}
	body := metricsText(m)
	for _, want := range []string{
		`obs_srv_search_total{caller="alice",op="search",outcome="hit"} 1`,
		`obs_srv_search_total{caller="alice",op="grep",outcome="hit"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
}
