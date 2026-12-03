package vaults

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// scopeAPI records the write scope its Apply saw.
type scopeAPI struct {
	fakeAPI
	scope   *[]string
	limited *bool
}

func (s scopeAPI) Apply(ctx context.Context, _ api.ApplyRequest) (api.ApplyResponse, error) {
	sp, l := auth.WriteScopeFrom(ctx)
	*s.scope, *s.limited = sp, l
	return api.ApplyResponse{}, nil
}

func TestApplyCarriesTheScopeOfTheSelectedVault(t *testing.T) {
	var sa, sb []string
	var la, lb bool
	vaults := map[string]*Vault{
		"a": {Name: "a", API: scopeAPI{scope: &sa, limited: &la}},
		"b": {Name: "b", API: scopeAPI{scope: &sb, limited: &lb}},
	}
	h := newTestHub(vaults, auth.Entry{User: "u", Key: "k", SHA256: "x", Vaults: []string{"a", "b"},
		WriteSpaces: map[string][]string{"a": {"notes"}}})
	for _, v := range []string{"a", "b"} {
		if _, err := h.Apply(WithRequested(ctxFor("u", "k"), v), api.ApplyRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if !la || !reflect.DeepEqual(sa, []string{"notes"}) {
		t.Errorf("vault a saw scope %v limited=%v", sa, la)
	}
	if lb {
		t.Errorf("vault b has no scope but saw %v", sb)
	}
}

func TestScopeChangeTakesEffectOnTheNextCall(t *testing.T) {
	var s []string
	var l bool
	vaults := map[string]*Vault{"a": {Name: "a", API: scopeAPI{scope: &s, limited: &l}}}
	h := newTestHub(vaults, auth.Entry{User: "u", Key: "k", SHA256: "x", Vaults: []string{"a"}})
	ctx := ctxFor("u", "k") // the principal of an open session, from before the change
	if _, err := h.Apply(ctx, api.ApplyRequest{}); err != nil || l {
		t.Fatalf("before: limited=%v err=%v", l, err)
	}
	h.Swap(&State{Vaults: vaults, Auth: auth.NewRegistry([]auth.Entry{
		{User: "u", Key: "k", SHA256: "x", Vaults: []string{"a"}, WriteSpaces: map[string][]string{"a": {}}}})})
	if _, err := h.Apply(ctx, api.ApplyRequest{}); err != nil || !l || len(s) != 0 {
		t.Fatalf("after: limited=%v scope=%v err=%v", l, s, err)
	}
}

func TestWhoamiShowsWriteSpaces(t *testing.T) {
	vaults := map[string]*Vault{"a": {Name: "a"}, "b": {Name: "b"}, "c": {Name: "c"}}
	h := newTestHub(vaults, auth.Entry{User: "u", Key: "k", SHA256: "x", Vaults: []string{"a", "b", "c"},
		WriteSpaces: map[string][]string{"a": {"notes"}, "b": {}}})
	r, err := h.Whoami(ctxFor("u", "k"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(r.Vaults)
	want := `[{"name":"a","write_spaces":["notes"]},{"name":"b","write_spaces":[]},{"name":"c"}]`
	if string(raw) != want {
		t.Errorf("vaults = %s\nwant     %s", raw, want)
	}
}
