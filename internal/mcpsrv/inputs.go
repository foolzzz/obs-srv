package mcpsrv

import "github.com/foolzzz/obs-srv/pkg/api"

// Input structs mirror the pkg/api requests field for field (so they convert
// directly) and add descriptions for the tool schemas.

type searchInput struct {
	Query string            `json:"query" jsonschema:"search terms separated by whitespace"`
	Limit int               `json:"limit,omitempty" jsonschema:"max hits, default 10, max 30"`
	Zones []string          `json:"zones,omitempty" jsonschema:"restrict to these zones; empty means the default search zones"`
	Tags  []string          `json:"tags,omitempty" jsonschema:"note must carry all of these tags"`
	Where map[string]string `json:"where,omitempty" jsonschema:"frontmatter field must equal value (string compare)"`
}

type grepInput struct {
	Pattern    string   `json:"pattern" jsonschema:"RE2 regular expression"`
	IgnoreCase bool     `json:"ignore_case,omitempty" jsonschema:"case-insensitive match"`
	Zones      []string `json:"zones,omitempty" jsonschema:"restrict to these zones; empty means the default search zones"`
	PathGlob   string   `json:"path_glob,omitempty" jsonschema:"only files whose path matches this glob"`
	Context    int      `json:"context,omitempty" jsonschema:"lines of context before and after, max 10"`
	Limit      int      `json:"limit,omitempty" jsonschema:"max matches, default 200, max 2000"`
}

type lsInput struct {
	Glob  string   `json:"glob,omitempty" jsonschema:"doublestar glob such as notes/**/*.md; empty lists everything"`
	Zones []string `json:"zones,omitempty" jsonschema:"restrict to these zones"`
}

type readInput struct {
	Paths   []string `json:"paths" jsonschema:"vault paths or link texts to read"`
	From    string   `json:"from,omitempty" jsonschema:"source note used to resolve link texts"`
	Lines   string   `json:"lines,omitempty" jsonschema:"line range a-b, a- or -b (1-based, inclusive)"`
	Heading string   `json:"heading,omitempty" jsonschema:"read only the section under this heading"`
}

type linksInput struct {
	Path string `json:"path" jsonschema:"vault path or link text of the note"`
	From string `json:"from,omitempty" jsonschema:"source note used to resolve a link text"`
}

type resolveInput struct {
	Link string `json:"link" jsonschema:"link text such as foo, dir/foo#bar or [[foo|alias]]"`
	From string `json:"from,omitempty" jsonschema:"source note the link is written in"`
}

type zonesInput struct {
	Zones []string `json:"zones,omitempty" jsonschema:"restrict to these zones"`
}

// Compile-time guarantees that the mirrored structs convert to the API types
// (conversion between struct types ignores tags, so a field drift fails here).
var (
	_ = api.SearchRequest(searchInput{})
	_ = api.GrepRequest(grepInput{})
	_ = api.LsRequest(lsInput{})
	_ = api.ReadRequest(readInput{})
	_ = api.LinksRequest(linksInput{})
	_ = api.ResolveRequest(resolveInput{})
	_ = api.TagsRequest(zonesInput{})
	_ = api.LintRequest(zonesInput{})
)

type applyInput struct {
	Ops    []opInput       `json:"ops" jsonschema:"operations applied together as one commit"`
	Reason string          `json:"reason" jsonschema:"one-line commit message describing the change"`
	Flags  map[string]bool `json:"flags,omitempty" jsonschema:"policy flags, e.g. allow_mine=true to write the personal zone"`
}

type opInput struct {
	Op      string  `json:"op" jsonschema:"one of write, edit, append, mv, rm"`
	Path    string  `json:"path" jsonschema:"vault path the operation applies to"`
	SHA256  *string `json:"sha256,omitempty" jsonschema:"sha256 from your last obs_read; required for edit, mv, rm and write over an existing file; for write an empty string means the file must not exist; ignored for append"`
	Content string  `json:"content,omitempty" jsonschema:"write: full file content"`
	Old     string  `json:"old,omitempty" jsonschema:"edit: text to replace; must occur exactly once"`
	New     string  `json:"new,omitempty" jsonschema:"edit: replacement text"`
	Text    string  `json:"text,omitempty" jsonschema:"append: text to add"`
	Heading string  `json:"heading,omitempty" jsonschema:"append: add at the end of this heading's section; empty means end of file"`
	To      string  `json:"to,omitempty" jsonschema:"mv: destination path; links to the note are rewritten"`
	Force   bool    `json:"force,omitempty" jsonschema:"rm: delete even if other notes link to it"`
}

func (in applyInput) toAPI() api.ApplyRequest {
	ops := make([]api.Op, len(in.Ops))
	for i, o := range in.Ops {
		ops[i] = api.Op(o)
	}
	return api.ApplyRequest{Ops: ops, Reason: in.Reason, Flags: in.Flags}
}
