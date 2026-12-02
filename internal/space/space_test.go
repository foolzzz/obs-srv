package space

import (
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func mustSet(t *testing.T) *Set {
	t.Helper()
	zs := Default()
	for i := range zs {
		if zs[i].Name == "generated" {
			zs[i].Registered = []string{"generated/report"}
		}
	}
	s, err := NewSet(zs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOf(t *testing.T) {
	s := mustSet(t)
	cases := []struct{ path, want string }{
		{"codex-mem/a.md", "codex-mem"},
		{"Codex-Mem/a.md", "codex-mem"},
		{"mine/x/y.md", "mine"},
		{"inbox/clip.md", "inbox"},
		{"AGENTS.md", RootName},
		{"_templates/t.md", RootName},
		{"codex-memo/a.md", RootName},
	}
	for _, c := range cases {
		if got := s.Of(c.path).Name; got != c.want {
			t.Errorf("Of(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestCheckWrite(t *testing.T) {
	s := mustSet(t)
	cases := []struct {
		path  string
		flags map[string]bool
		code  api.ErrorCode // "" = allowed
	}{
		{"codex-mem/a.md", nil, ""},
		{"mine/a.md", nil, api.CodeForbidden},
		{"mine/a.md", map[string]bool{"allow_mine": true}, ""},
		{"generated/report/x.md", nil, ""},
		{"generated/Report/x.md", nil, ""},
		{"generated/other/x.md", nil, api.CodeForbidden},
		{"generated/reports/x.md", nil, api.CodeForbidden},
		{"AGENTS.md", nil, ""},
	}
	for _, c := range cases {
		err := s.CheckWrite(c.path, c.flags)
		if c.code == "" && err != nil {
			t.Errorf("CheckWrite(%q) = %v, want nil", c.path, err)
		}
		if c.code != "" && !api.IsCode(err, c.code) {
			t.Errorf("CheckWrite(%q) = %v, want %s", c.path, err, c.code)
		}
	}
}

func TestFilter(t *testing.T) {
	s := mustSet(t)
	def, err := s.Filter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !def["codex-mem"] || !def["mine"] || !def[RootName] || def["inbox"] {
		t.Errorf("default filter = %v", def)
	}
	if _, err := s.Filter([]string{"nope"}); !api.IsCode(err, api.CodeBadRequest) {
		t.Errorf("unknown space: %v", err)
	}
}

func TestNewSetErrors(t *testing.T) {
	bad := [][]Space{
		{{Name: "", Prefix: "a/"}},
		{{Name: "a", Prefix: "a/"}, {Name: "a", Prefix: "b/"}},
		{{Name: "a", Prefix: "a/", Write: WriteFlag}},
		{{Name: "a", Prefix: "a/", Write: "maybe"}},
	}
	for i, zs := range bad {
		if _, err := NewSet(zs); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}
