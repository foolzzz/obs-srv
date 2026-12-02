package spaces

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/service"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// fakeAPI embeds the interface so only the methods under test need bodies.
type fakeAPI struct {
	service.API
	hits    []api.SearchHit
	matches []api.GrepMatch
	trunc   bool
}

func (f fakeAPI) Search(_ context.Context, r api.SearchRequest) (api.SearchResponse, error) {
	return api.SearchResponse{Hits: f.hits, Total: len(f.hits)}, nil
}

func (f fakeAPI) Grep(_ context.Context, r api.GrepRequest) (api.GrepResponse, error) {
	return api.GrepResponse{Matches: f.matches, Truncated: f.trunc}, nil
}

func hit(path string, score float64) api.SearchHit {
	h := api.SearchHit{Score: score}
	h.Path = path
	return h
}

func newTestHub(spaces map[string]*Space, entries ...auth.Entry) *Hub {
	return NewHub(&State{Auth: auth.NewRegistry(entries), Spaces: spaces})
}

func ctxFor(user, key string) context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{User: user, Key: key})
}

func TestSearchMergeOrder(t *testing.T) {
	spaces := map[string]*Space{
		"b": {Name: "b", API: fakeAPI{hits: []api.SearchHit{hit("z.md", 2), hit("a.md", 1)}}},
		"a": {Name: "a", API: fakeAPI{hits: []api.SearchHit{hit("z.md", 2), hit("m.md", 2), hit("a.md", 1)}}},
	}
	h := newTestHub(spaces, auth.Entry{User: "u", Key: "k", SHA256: "x", Spaces: []string{"a", "b"}})
	tests := []struct {
		limit     int
		want      []string
		wantTotal int
	}{
		{limit: 100, want: []string{"a:m.md", "a:z.md", "b:z.md", "a:a.md", "b:a.md"}, wantTotal: 5},
		{limit: 2, want: []string{"a:m.md", "a:z.md"}, wantTotal: 5},
	}
	for _, tc := range tests {
		r, err := h.Search(ctxFor("u", "k"), api.SearchRequest{Query: "q", Limit: tc.limit})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, x := range r.Hits {
			got = append(got, x.Space+":"+x.Path)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") || r.Total != tc.wantTotal {
			t.Errorf("limit %d: hits %v total %d, want %v total %d", tc.limit, got, r.Total, tc.want, tc.wantTotal)
		}
	}
}

func TestGrepMergeTruncation(t *testing.T) {
	m := func(p string) api.GrepMatch { return api.GrepMatch{Path: p} }
	spaces := map[string]*Space{
		"a": {Name: "a", API: fakeAPI{matches: []api.GrepMatch{m("1"), m("2")}}},
		"b": {Name: "b", API: fakeAPI{matches: []api.GrepMatch{m("3")}, trunc: true}},
	}
	h := newTestHub(spaces, auth.Entry{User: "u", Key: "k", SHA256: "x", Spaces: []string{"a", "b"}})
	r, err := h.Grep(ctxFor("u", "k"), api.GrepRequest{Pattern: "x", Limit: 100})
	if err != nil || len(r.Matches) != 3 || !r.Truncated || r.Matches[2].Space != "b" {
		t.Errorf("a space's own truncation must carry over: %+v, %v", r, err)
	}
	r, err = h.Grep(ctxFor("u", "k"), api.GrepRequest{Pattern: "x", Limit: 2})
	if err != nil || len(r.Matches) != 2 || !r.Truncated {
		t.Errorf("limit across spaces: %+v, %v", r, err)
	}
}

func TestReadyNamesTheSpace(t *testing.T) {
	ok := func() (bool, string) { return true, "" }
	stuck := func() (bool, string) { return false, "index not built" }
	h := newTestHub(map[string]*Space{
		"a": {Name: "a", Ready: ok}, "b": {Name: "b", Ready: stuck}, "c": {Name: "c"},
	})
	if got, why := h.Ready(); got || why != "space b: index not built" {
		t.Errorf("Ready = %v, %q", got, why)
	}
	h.Swap(&State{Auth: auth.NewRegistry(nil), Spaces: map[string]*Space{"a": {Name: "a", Ready: ok}}})
	if got, _ := h.Ready(); !got {
		t.Error("not ready after the stuck space was removed")
	}
}

func TestChooseRejectsStalePrincipal(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	h := newTestHub(map[string]*Space{"a": {Name: "a", API: fakeAPI{}}},
		auth.Entry{User: "u", Key: "old", SHA256: "x", Spaces: []string{"a"}, Expires: &past})
	if _, err := h.Search(ctxFor("u", "old"), api.SearchRequest{Query: "q"}); !api.IsCode(err, api.CodeUnauthorized) {
		t.Errorf("expired key: %v", err)
	}
	if _, err := h.Search(context.Background(), api.SearchRequest{Query: "q"}); !api.IsCode(err, api.CodeUnauthorized) {
		t.Errorf("no principal: %v", err)
	}
}
