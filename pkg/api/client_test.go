package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

var _ service.API = (*api.Client)(nil)

func newClient(t *testing.T, h http.HandlerFunc) *api.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &api.Client{BaseURL: srv.URL + "/", Token: "tok-1"}
}

func TestClientSuccessSendsAuthAndBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != api.PathSearch {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Errorf("Authorization = %q", got)
		}
		var req api.SearchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Query != "tomato" || req.Limit != 3 {
			t.Errorf("request = %+v err=%v", req, err)
		}
		json.NewEncoder(w).Encode(api.SearchResponse{Total: 1, Hits: []api.SearchHit{{Score: 2}}})
	})
	got, err := c.Search(context.Background(), api.SearchRequest{Query: "tomato", Limit: 3})
	if err != nil || got.Total != 1 || len(got.Hits) != 1 {
		t.Fatalf("got %+v err=%v", got, err)
	}
}

func TestClientStatusUsesGET(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != api.PathStatus {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(api.StatusResponse{Version: "v1", Caller: "alice"})
	})
	got, err := c.Status(context.Background())
	if err != nil || got.Caller != "alice" {
		t.Fatalf("got %+v err=%v", got, err)
	}
}

func TestClientRoutes(t *testing.T) {
	var path string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Write([]byte("{}"))
	})
	ctx := context.Background()
	calls := map[string]func() error{
		api.PathGrep:      func() error { _, err := c.Grep(ctx, api.GrepRequest{}); return err },
		api.PathLs:        func() error { _, err := c.Ls(ctx, api.LsRequest{}); return err },
		api.PathRead:      func() error { _, err := c.Read(ctx, api.ReadRequest{}); return err },
		api.PathBacklinks: func() error { _, err := c.Backlinks(ctx, api.LinksRequest{}); return err },
		api.PathOutlinks:  func() error { _, err := c.Outlinks(ctx, api.LinksRequest{}); return err },
		api.PathResolve:   func() error { _, err := c.Resolve(ctx, api.ResolveRequest{}); return err },
		api.PathTags:      func() error { _, err := c.Tags(ctx, api.TagsRequest{}); return err },
		api.PathLint:      func() error { _, err := c.Lint(ctx, api.LintRequest{}); return err },
		api.PathApply:     func() error { _, err := c.Apply(ctx, api.ApplyRequest{}); return err },
	}
	for want, call := range calls {
		if err := call(); err != nil || path != want {
			t.Errorf("route %s: path=%s err=%v", want, path, err)
		}
	}
}

func TestClientErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		wantCode api.ErrorCode
		wantMsg  string
	}{
		{"envelope", 409, `{"error":{"code":"conflict","message":"sha mismatch"}}`, api.CodeConflict, "sha mismatch"},
		{"envelope code wins over status", 400, `{"error":{"code":"too_large","message":"big"}}`, api.CodeTooLarge, "big"},
		{"html from proxy", 502, `<html>bad gateway</html>`, api.CodeInternal, ""},
		{"empty 401", 401, ``, api.CodeUnauthorized, "Unauthorized"},
		{"plain 404", 404, `nope`, api.CodeNotFound, ""},
		{"429", 429, `{}`, api.CodeRateLimited, ""},
		{"503", 503, `x`, api.CodeNotReady, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			})
			_, err := c.Lint(context.Background(), api.LintRequest{})
			var e *api.Error
			if !asError(err, &e) {
				t.Fatalf("err = %v, want *api.Error", err)
			}
			if e.Code != tt.wantCode {
				t.Errorf("code = %s, want %s", e.Code, tt.wantCode)
			}
			if tt.wantMsg != "" && e.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", e.Message, tt.wantMsg)
			}
		})
	}
}

func asError(err error, target **api.Error) bool {
	e, ok := err.(*api.Error)
	*target = e
	return ok
}

func TestClientHonoursContext(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Tags(ctx, api.TagsRequest{}); err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestClientBadSuccessBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("not json")) })
	if _, err := c.Tags(context.Background(), api.TagsRequest{}); err == nil {
		t.Fatal("expected decode error")
	}
}
