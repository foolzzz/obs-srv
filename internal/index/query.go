package index

import (
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Query functions operate on a snapshot and are policy-free: the service
// layer validates input, computes the zone filter and applies limits'
// defaults before calling them. zones is a membership set of zone names;
// a nil set means "all zones".

// Search ranks notes by query terms (see the design doc, section "读接口").
func (s *Snapshot) Search(req api.SearchRequest, zones map[string]bool) api.SearchResponse {
	panic("Snapshot.Search: not implemented")
}

// Grep runs an RE2 pattern line by line over notes.
func (s *Snapshot) Grep(req api.GrepRequest, zones map[string]bool) (api.GrepResponse, error) {
	panic("Snapshot.Grep: not implemented")
}

// Ls lists files matching a doublestar glob.
func (s *Snapshot) Ls(req api.LsRequest, zones map[string]bool) (api.LsResponse, error) {
	panic("Snapshot.Ls: not implemented")
}

// Tags aggregates tags over notes.
func (s *Snapshot) Tags(zones map[string]bool) api.TagsResponse {
	panic("Snapshot.Tags: not implemented")
}

// LintInput carries zone rules the snapshot needs for lint.
type LintInput struct {
	RequiredFields map[string][]string // zone name -> required frontmatter fields
	StaleDays      map[string]int      // zone name -> stale threshold in days (uses frontmatter imported_at)
	GeneratedZone  string              // zone whose first-level directories must be registered
	Registered     []string            // registered directory prefixes in GeneratedZone
}

// Lint reports unresolved and ambiguous links, missing fields, stale inbox
// items and unregistered generated directories. ExternalCommits is filled by
// the service from git.
func (s *Snapshot) Lint(in LintInput, zones map[string]bool, now time.Time) api.LintResponse {
	panic("Snapshot.Lint: not implemented")
}

// Meta converts a file (and its note, if any) to api.NoteMeta.
func (s *Snapshot) Meta(path string) (api.NoteMeta, bool) {
	panic("Snapshot.Meta: not implemented")
}

// ToAPILink converts a resolved link to its wire form.
func ToAPILink(l ResolvedLink, lineText string) api.Link {
	panic("index.ToAPILink: not implemented")
}
