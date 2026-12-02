package mcpsrv

import "github.com/foolzzz/obs-srv/pkg/api"

// Input structs mirror the pkg/api requests field for field (so they convert
// directly) and add descriptions for the tool schemas.

type searchInput struct {
	Mode   string            `json:"mode,omitempty" jsonschema:"keyword (default) or obsidian (Obsidian search syntax with operators such as tag:, path:, line:, [prop:value], OR, -term)"`
	Query  string            `json:"query" jsonschema:"search terms separated by whitespace, or an Obsidian search query when mode is obsidian"`
	Limit  int               `json:"limit,omitempty" jsonschema:"max hits, default 10, max 200"`
	Spaces []string          `json:"spaces,omitempty" jsonschema:"restrict to these spaces; empty means the default search spaces"`
	Tags   []string          `json:"tags,omitempty" jsonschema:"note must carry all of these tags"`
	Where  map[string]string `json:"where,omitempty" jsonschema:"frontmatter field must equal value (string compare)"`
}

type grepInput struct {
	Pattern    string   `json:"pattern" jsonschema:"RE2 regular expression"`
	IgnoreCase bool     `json:"ignore_case,omitempty" jsonschema:"case-insensitive match"`
	Spaces     []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces; empty means the default search spaces"`
	PathGlob   string   `json:"path_glob,omitempty" jsonschema:"only files whose path matches this glob"`
	Context    int      `json:"context,omitempty" jsonschema:"lines of context before and after, max 10"`
	Limit      int      `json:"limit,omitempty" jsonschema:"max matches, default 200, max 2000"`
}

type lsInput struct {
	Glob   string   `json:"glob,omitempty" jsonschema:"doublestar glob such as notes/**/*.md; empty lists everything"`
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces"`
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

type spacesInput struct {
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces"`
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
	_ = api.TagsRequest(spacesInput{})
	_ = api.LintRequest(spacesInput{})
)

type applyInput struct {
	Ops    []opInput       `json:"ops" jsonschema:"operations applied together as one commit"`
	Reason string          `json:"reason" jsonschema:"one-line commit message describing the change"`
	Flags  map[string]bool `json:"flags,omitempty" jsonschema:"policy flags, e.g. allow_mine=true to write the personal space"`
}

type opInput struct {
	Op      string  `json:"op" jsonschema:"one of write, edit, append, prepend, mv, rm, prop_set, prop_rm, task"`
	Path    string  `json:"path" jsonschema:"vault path the operation applies to"`
	SHA256  *string `json:"sha256,omitempty" jsonschema:"sha256 from your last obs_read; required for edit, mv, rm, prop_set, prop_rm, task and write over an existing file; for write an empty string means the file must not exist; ignored for append"`
	Content string  `json:"content,omitempty" jsonschema:"write: full file content"`
	Old     string  `json:"old,omitempty" jsonschema:"edit: text to replace; must occur exactly once"`
	New     string  `json:"new,omitempty" jsonschema:"edit: replacement text"`
	Text    string  `json:"text,omitempty" jsonschema:"append, prepend: text to add"`
	Heading string  `json:"heading,omitempty" jsonschema:"append: end of this heading's section (empty = end of file); prepend: right after this heading line (empty = start of the body, after frontmatter)"`
	To      string  `json:"to,omitempty" jsonschema:"mv: destination path; links to the note are rewritten"`
	Force   bool    `json:"force,omitempty" jsonschema:"rm: delete even if other notes link to it"`
	Name    string  `json:"name,omitempty" jsonschema:"prop_set, prop_rm: frontmatter property name"`
	Value   any     `json:"value,omitempty" jsonschema:"prop_set: property value (string, number, boolean or list)"`
	Line    int     `json:"line,omitempty" jsonschema:"task: 1-based line of the task, as returned by obs_tasks"`
	Status  string  `json:"status,omitempty" jsonschema:"task: new status character: x for done, a space for todo"`
}

func (in applyInput) toAPI() api.ApplyRequest {
	ops := make([]api.Op, len(in.Ops))
	for i, o := range in.Ops {
		ops[i] = api.Op(o)
	}
	return api.ApplyRequest{Ops: ops, Reason: in.Reason, Flags: in.Flags}
}

type outlineInput struct {
	Path string `json:"path" jsonschema:"vault path or link text of the note"`
	From string `json:"from,omitempty" jsonschema:"source note used to resolve a link text"`
}

type aliasesInput struct {
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces; empty means all"`
}

type graphInput struct {
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces; empty means all"`
	All    bool     `json:"all,omitempty" jsonschema:"include non-markdown files such as attachments"`
}

type foldersInput struct {
	Prefix string   `json:"prefix,omitempty" jsonschema:"only folders under this path"`
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces"`
}

type propertiesInput struct {
	Spaces []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces"`
	Name   string   `json:"name,omitempty" jsonschema:"also return every note's value of this property"`
}

type tasksInput struct {
	Spaces   []string `json:"spaces,omitempty" jsonschema:"restrict to these spaces"`
	PathGlob string   `json:"path_glob,omitempty" jsonschema:"only files whose path matches this glob"`
	Status   string   `json:"status,omitempty" jsonschema:"todo, done, or empty for all"`
	Limit    int      `json:"limit,omitempty" jsonschema:"max tasks, default 500, max 5000"`
}

type historyInput struct {
	Path  string `json:"path" jsonschema:"vault path of the file"`
	Limit int    `json:"limit,omitempty" jsonschema:"max commits, default 20, max 200"`
}

type historyReadInput struct {
	Path   string `json:"path" jsonschema:"vault path of the file"`
	Commit string `json:"commit" jsonschema:"commit hash (full or abbreviated)"`
}

type historyDiffInput struct {
	Path string `json:"path" jsonschema:"vault path of the file"`
	From string `json:"from" jsonschema:"commit hash to diff from"`
	To   string `json:"to,omitempty" jsonschema:"commit hash to diff to; empty means the current content"`
}

type wordCountInput struct {
	Path string `json:"path" jsonschema:"vault path or link text of the note"`
	From string `json:"from,omitempty" jsonschema:"source note used to resolve a link text"`
}

type templateReadInput struct {
	Name    string `json:"name" jsonschema:"template name without .md"`
	Resolve bool   `json:"resolve,omitempty" jsonschema:"replace {{title}}, {{date}}, {{time}} variables"`
	Title   string `json:"title,omitempty" jsonschema:"value for {{title}}"`
	Date    string `json:"date,omitempty" jsonschema:"RFC 3339 time or YYYY-MM-DD for {{date}}/{{time}}; empty means now"`
}

type dailyInput struct {
	Date string `json:"date,omitempty" jsonschema:"YYYY-MM-DD; empty means today in the server's time zone"`
}

type baseViewsInput struct {
	Path string `json:"path" jsonschema:"vault path of the .base file"`
}

type baseQueryInput struct {
	Path string `json:"path" jsonschema:"vault path of the .base file"`
	View string `json:"view,omitempty" jsonschema:"view name; empty means the first view"`
}
