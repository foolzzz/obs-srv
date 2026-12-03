// Package space classifies vault paths into spaces and enforces the per-space
// rules that apply to every caller alike (there are no per-caller privileges
// here; a key's write scope, enforced by the service, only narrows which spaces
// that key may write).
package space

import (
	"fmt"
	"sort"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// WritePolicy controls writes into a space.
type WritePolicy string

const (
	WriteAllow      WritePolicy = "allow"      // anyone may write
	WriteFlag       WritePolicy = "flag"       // request must carry Space.Flag = true
	WriteRegistered WritePolicy = "registered" // only under one of Space.Registered prefixes
	WriteDeny       WritePolicy = "deny"
)

// Space is one top-level area of the vault.
type Space struct {
	Name           string      `yaml:"name"`
	Prefix         string      `yaml:"prefix"` // e.g. "codex-mem/"; "" only for the root fallback space
	Git            bool        `yaml:"git"`    // tracked by git: writes are committed
	Write          WritePolicy `yaml:"write"`
	Flag           string      `yaml:"flag,omitempty"`       // for WriteFlag
	Registered     []string    `yaml:"registered,omitempty"` // for WriteRegistered, e.g. "generated/report/"
	SearchDefault  bool        `yaml:"search_default"`       // included in search/grep when no spaces given
	Untrusted      bool        `yaml:"untrusted,omitempty"`  // content is labelled with api.UntrustedNotice
	CommitPrefix   string      `yaml:"commit_prefix,omitempty"`
	RequiredFields []string    `yaml:"required_fields,omitempty"` // lint: frontmatter fields every note must have
	StaleDays      int         `yaml:"stale_days,omitempty"`      // lint: notes whose imported_at is older are stale
}

// Set is an ordered collection of spaces plus a root fallback.
type Set struct {
	spaces []Space // sorted by prefix length, longest first
	root   Space
}

// RootName is the name of the fallback space for paths outside every prefix.
const RootName = "root"

// NewSet validates spaces and builds a Set. A space with an empty prefix
// replaces the default root space.
func NewSet(spaces []Space) (*Set, error) {
	s := &Set{root: Space{Name: RootName, Git: true, Write: WriteAllow, SearchDefault: true, CommitPrefix: "vault:"}}
	seen := map[string]bool{}
	for _, z := range spaces {
		if z.Name == "" {
			return nil, fmt.Errorf("space with prefix %q has no name", z.Prefix)
		}
		if seen[z.Name] {
			return nil, fmt.Errorf("duplicate space name %q", z.Name)
		}
		seen[z.Name] = true
		switch z.Write {
		case WriteAllow, WriteDeny, WriteRegistered:
		case WriteFlag:
			if z.Flag == "" {
				return nil, fmt.Errorf("space %q: write policy flag needs a flag name", z.Name)
			}
		case "":
			z.Write = WriteAllow
		default:
			return nil, fmt.Errorf("space %q: unknown write policy %q", z.Name, z.Write)
		}
		if z.Prefix == "" {
			s.root = z
			continue
		}
		if !strings.HasSuffix(z.Prefix, "/") {
			z.Prefix += "/"
		}
		if z.CommitPrefix == "" {
			z.CommitPrefix = z.Name + ":"
		}
		s.spaces = append(s.spaces, z)
	}
	sort.SliceStable(s.spaces, func(i, j int) bool { return len(s.spaces[i].Prefix) > len(s.spaces[j].Prefix) })
	return s, nil
}

// Default returns the space layout of the reference vault: an authoritative
// knowledge space, a personal space, an untrusted import inbox and a generated
// space writable only by registered generators.
func Default() []Space {
	return []Space{
		{Name: "codex-mem", Prefix: "codex-mem/", Git: true, Write: WriteAllow, SearchDefault: true,
			RequiredFields: []string{"kind", "summary"}},
		{Name: "mine", Prefix: "mine/", Git: true, Write: WriteFlag, Flag: "allow_mine", SearchDefault: true},
		{Name: "inbox", Prefix: "inbox/", Git: false, Write: WriteAllow, Untrusted: true, StaleDays: 30},
		{Name: "generated", Prefix: "generated/", Git: false, Write: WriteRegistered},
	}
}

// Of returns the space of a clean vault path.
func (s *Set) Of(path string) *Space {
	lp := strings.ToLower(path)
	for i := range s.spaces {
		if strings.HasPrefix(lp, strings.ToLower(s.spaces[i].Prefix)) {
			return &s.spaces[i]
		}
	}
	return &s.root
}

// Get returns a space by name.
func (s *Set) Get(name string) (*Space, bool) {
	if name == s.root.Name {
		return &s.root, true
	}
	for i := range s.spaces {
		if s.spaces[i].Name == name {
			return &s.spaces[i], true
		}
	}
	return nil, false
}

// All returns every space, root last.
func (s *Set) All() []Space {
	out := append([]Space(nil), s.spaces...)
	return append(out, s.root)
}

// Filter turns a requested space list into a membership set. An empty request
// selects spaces with SearchDefault. Unknown names are an error.
func (s *Set) Filter(requested []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(requested) == 0 {
		for _, z := range s.All() {
			if z.SearchDefault {
				out[z.Name] = true
			}
		}
		return out, nil
	}
	for _, name := range requested {
		if _, ok := s.Get(name); !ok {
			return nil, api.Errorf(api.CodeBadRequest, "unknown space %q", name)
		}
		out[name] = true
	}
	return out, nil
}

// CheckWrite enforces the space write policy for a clean vault path.
func (s *Set) CheckWrite(path string, flags map[string]bool) error {
	z := s.Of(path)
	switch z.Write {
	case WriteAllow:
		return nil
	case WriteDeny:
		return api.Errorf(api.CodeForbidden, "space %q is read-only", z.Name)
	case WriteFlag:
		if flags[z.Flag] {
			return nil
		}
		return api.Errorf(api.CodeForbidden, "writing to space %q requires flag %q", z.Name, z.Flag)
	case WriteRegistered:
		lp := strings.ToLower(path)
		for _, r := range z.Registered {
			r = strings.ToLower(strings.TrimSuffix(r, "/") + "/")
			if strings.HasPrefix(lp, r) {
				return nil
			}
		}
		return api.Errorf(api.CodeForbidden, "space %q only accepts writes under registered directories", z.Name)
	}
	return api.Errorf(api.CodeForbidden, "space %q: unknown write policy", z.Name)
}
