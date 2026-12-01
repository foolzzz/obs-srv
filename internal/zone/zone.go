// Package zone classifies vault paths into zones and enforces the per-zone
// rules that apply to every caller alike (there are no per-caller privileges).
package zone

import (
	"fmt"
	"sort"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// WritePolicy controls writes into a zone.
type WritePolicy string

const (
	WriteAllow      WritePolicy = "allow"      // anyone may write
	WriteFlag       WritePolicy = "flag"       // request must carry Zone.Flag = true
	WriteRegistered WritePolicy = "registered" // only under one of Zone.Registered prefixes
	WriteDeny       WritePolicy = "deny"
)

// Zone is one top-level area of the vault.
type Zone struct {
	Name           string      `yaml:"name"`
	Prefix         string      `yaml:"prefix"` // e.g. "codex-mem/"; "" only for the root fallback zone
	Git            bool        `yaml:"git"`    // tracked by git: writes are committed
	Write          WritePolicy `yaml:"write"`
	Flag           string      `yaml:"flag,omitempty"`       // for WriteFlag
	Registered     []string    `yaml:"registered,omitempty"` // for WriteRegistered, e.g. "generated/report/"
	SearchDefault  bool        `yaml:"search_default"`       // included in search/grep when no zones given
	Untrusted      bool        `yaml:"untrusted,omitempty"`  // content is labelled with api.UntrustedNotice
	CommitPrefix   string      `yaml:"commit_prefix,omitempty"`
	RequiredFields []string    `yaml:"required_fields,omitempty"` // lint: frontmatter fields every note must have
	StaleDays      int         `yaml:"stale_days,omitempty"`      // lint: notes whose imported_at is older are stale
}

// Set is an ordered collection of zones plus a root fallback.
type Set struct {
	zones []Zone // sorted by prefix length, longest first
	root  Zone
}

// RootName is the name of the fallback zone for paths outside every prefix.
const RootName = "root"

// NewSet validates zones and builds a Set. A zone with an empty prefix
// replaces the default root zone.
func NewSet(zones []Zone) (*Set, error) {
	s := &Set{root: Zone{Name: RootName, Git: true, Write: WriteAllow, SearchDefault: true, CommitPrefix: "vault:"}}
	seen := map[string]bool{}
	for _, z := range zones {
		if z.Name == "" {
			return nil, fmt.Errorf("zone with prefix %q has no name", z.Prefix)
		}
		if seen[z.Name] {
			return nil, fmt.Errorf("duplicate zone name %q", z.Name)
		}
		seen[z.Name] = true
		switch z.Write {
		case WriteAllow, WriteDeny, WriteRegistered:
		case WriteFlag:
			if z.Flag == "" {
				return nil, fmt.Errorf("zone %q: write policy flag needs a flag name", z.Name)
			}
		case "":
			z.Write = WriteAllow
		default:
			return nil, fmt.Errorf("zone %q: unknown write policy %q", z.Name, z.Write)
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
		s.zones = append(s.zones, z)
	}
	sort.SliceStable(s.zones, func(i, j int) bool { return len(s.zones[i].Prefix) > len(s.zones[j].Prefix) })
	return s, nil
}

// Default returns the zone layout of the reference vault: an authoritative
// knowledge zone, a personal zone, an untrusted import inbox and a generated
// zone writable only by registered generators.
func Default() []Zone {
	return []Zone{
		{Name: "codex-mem", Prefix: "codex-mem/", Git: true, Write: WriteAllow, SearchDefault: true,
			RequiredFields: []string{"kind", "summary"}},
		{Name: "mine", Prefix: "mine/", Git: true, Write: WriteFlag, Flag: "allow_mine", SearchDefault: true},
		{Name: "inbox", Prefix: "inbox/", Git: false, Write: WriteAllow, Untrusted: true, StaleDays: 30},
		{Name: "generated", Prefix: "generated/", Git: false, Write: WriteRegistered},
	}
}

// Of returns the zone of a clean vault path.
func (s *Set) Of(path string) *Zone {
	lp := strings.ToLower(path)
	for i := range s.zones {
		if strings.HasPrefix(lp, strings.ToLower(s.zones[i].Prefix)) {
			return &s.zones[i]
		}
	}
	return &s.root
}

// Get returns a zone by name.
func (s *Set) Get(name string) (*Zone, bool) {
	if name == s.root.Name {
		return &s.root, true
	}
	for i := range s.zones {
		if s.zones[i].Name == name {
			return &s.zones[i], true
		}
	}
	return nil, false
}

// All returns every zone, root last.
func (s *Set) All() []Zone {
	out := append([]Zone(nil), s.zones...)
	return append(out, s.root)
}

// Filter turns a requested zone list into a membership set. An empty request
// selects zones with SearchDefault. Unknown names are an error.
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
			return nil, api.Errorf(api.CodeBadRequest, "unknown zone %q", name)
		}
		out[name] = true
	}
	return out, nil
}

// CheckWrite enforces the zone write policy for a clean vault path.
func (s *Set) CheckWrite(path string, flags map[string]bool) error {
	z := s.Of(path)
	switch z.Write {
	case WriteAllow:
		return nil
	case WriteDeny:
		return api.Errorf(api.CodeForbidden, "zone %q is read-only", z.Name)
	case WriteFlag:
		if flags[z.Flag] {
			return nil
		}
		return api.Errorf(api.CodeForbidden, "writing to zone %q requires flag %q", z.Name, z.Flag)
	case WriteRegistered:
		lp := strings.ToLower(path)
		for _, r := range z.Registered {
			r = strings.ToLower(strings.TrimSuffix(r, "/") + "/")
			if strings.HasPrefix(lp, r) {
				return nil
			}
		}
		return api.Errorf(api.CodeForbidden, "zone %q only accepts writes under registered directories", z.Name)
	}
	return api.Errorf(api.CodeForbidden, "zone %q: unknown write policy", z.Name)
}
