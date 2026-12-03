package service

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestApplyHonoursTheKeyWriteScope(t *testing.T) {
	app := func(p string) api.Op { return api.Op{Op: api.OpAppend, Path: p, Text: "x"} }
	mv := func(from, to string) api.Op { return api.Op{Op: api.OpMove, Path: from, To: to} }
	tests := []struct {
		name      string
		scope     []string // nil = no scope in the context
		flags     map[string]bool
		ops       []api.Op
		wantErr   string // substring of the 403 message; "" = accepted
		wantStore int    // ops that reach the store
	}{
		{name: "no scope is unrestricted", ops: []api.Op{app("codex-mem/a.md"), app("a.md")}, wantStore: 2},
		{name: "write inside the scope", scope: []string{"codex-mem"}, ops: []api.Op{app("codex-mem/a.md")}, wantStore: 1},
		{name: "write at the vault root", scope: []string{"codex-mem"}, ops: []api.Op{app("a.md")},
			wantErr: `this key may not write space "root"; it may write: codex-mem`},
		{name: "root named in the scope", scope: []string{"root"}, ops: []api.Op{app("a.md")}, wantStore: 1},
		{name: "move from allowed to disallowed", scope: []string{"codex-mem"}, ops: []api.Op{mv("codex-mem/a.md", "inbox/a.md")},
			wantErr: `may not write space "inbox"`},
		{name: "move from disallowed to allowed", scope: []string{"codex-mem"}, ops: []api.Op{mv("inbox/a.md", "codex-mem/a.md")},
			wantErr: `may not write space "inbox"`},
		{name: "one disallowed op rejects the batch", scope: []string{"codex-mem"},
			ops: []api.Op{app("codex-mem/a.md"), app("codex-mem/b.md"), app("inbox/c.md")}, wantErr: `may not write space "inbox"`},
		{name: "read-only key", scope: []string{}, ops: []api.Op{app("codex-mem/a.md")},
			wantErr: "it may write: nothing (read-only)"},
		{name: "flag space in scope still needs the flag", scope: []string{"mine"}, ops: []api.Op{app("mine/a.md")},
			wantErr: "allow_mine"},
		{name: "flag space in scope with the flag", scope: []string{"mine"}, flags: map[string]bool{"allow_mine": true},
			ops: []api.Op{app("mine/a.md")}, wantStore: 1},
		{name: "scope does not lift a deny policy", scope: []string{"archive"}, ops: []api.Op{app("archive/a.md")},
			wantErr: "archive"},
		{name: "scope naming a missing space matches nothing", scope: []string{"gone"}, ops: []api.Op{app("codex-mem/a.md")},
			wantErr: "it may write: gone"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			ctx := asCaller("alice")
			if tc.scope != nil {
				ctx = auth.WithWriteScope(ctx, tc.scope)
			}
			_, err := f.svc.Apply(ctx, api.ApplyRequest{Reason: "r", Flags: tc.flags, Ops: tc.ops})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if len(f.store.req.Ops) != tc.wantStore {
					t.Errorf("store got %d ops, want %d", len(f.store.req.Ops), tc.wantStore)
				}
				return
			}
			wantCode(t, err, api.CodeForbidden)
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %q, want it to contain %q", err, tc.wantErr)
			}
			if f.store.calls != 0 {
				t.Errorf("a rejected batch reached the store (%d calls)", f.store.calls)
			}
		})
	}
}

func TestApplyCountsKeyScopeDenials(t *testing.T) {
	f := newFixture(t, nil)
	_, err := f.svc.Apply(auth.WithWriteScope(asCaller("alice"), []string{"codex-mem"}),
		api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "inbox/a.md", Text: "x"}}})
	wantCode(t, err, api.CodeForbidden)
	w := httptest.NewRecorder()
	f.m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := `obs_srv_denied_total{caller="alice",op="append",reason="key_scope",space="inbox"} 1`
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("metrics lack %s", want)
	}
}
