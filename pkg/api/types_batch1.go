package api

// Routes added for Obsidian-parity reads and git history. All are JSON POST.
const (
	PathOutline     = "/v1/outline"
	PathAliases     = "/v1/aliases"
	PathOrphans     = "/v1/orphans"
	PathDeadends    = "/v1/deadends"
	PathFolders     = "/v1/folders"
	PathProperties  = "/v1/properties"
	PathTasks       = "/v1/tasks"
	PathHistory     = "/v1/history"
	PathHistoryRead = "/v1/history/read"
	PathHistoryDiff = "/v1/history/diff"
)

// ---- outline ----

type OutlineRequest struct {
	Path string `json:"path"` // vault path or link text
	From string `json:"from,omitempty"`
}

type Heading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"` // 1-based
}

type OutlineResponse struct {
	Path     string    `json:"path"`
	Headings []Heading `json:"headings"`
}

// ---- aliases ----

type AliasesRequest struct {
	Spaces []string `json:"spaces,omitempty"` // empty = all spaces
}

type AliasEntry struct {
	Alias string `json:"alias"`
	Path  string `json:"path"`
}

type AliasesResponse struct {
	Aliases []AliasEntry `json:"aliases"` // sorted by alias (case-insensitive), then path
}

// ---- orphans / deadends ----

// GraphRequest selects files for link-graph listings.
type GraphRequest struct {
	Spaces []string `json:"spaces,omitempty"` // empty = all spaces
	All    bool     `json:"all,omitempty"`    // include non-markdown files (attachments)
}

// PathsResponse is a sorted list of vault paths.
type PathsResponse struct {
	Paths []string `json:"paths"`
}

// ---- folders ----

type FoldersRequest struct {
	Prefix string   `json:"prefix,omitempty"` // only folders under this path
	Spaces []string `json:"spaces,omitempty"`
}

type FolderInfo struct {
	Path  string `json:"path"`
	Files int    `json:"files"` // files directly inside
	Notes int    `json:"notes"` // markdown files directly inside
}

type FoldersResponse struct {
	Folders []FolderInfo `json:"folders"` // sorted by path
}

// ---- properties ----

type PropertiesRequest struct {
	Spaces []string `json:"spaces,omitempty"`
	Name   string   `json:"name,omitempty"` // when set, also return each note's value of this property
}

type PropertyInfo struct {
	Name  string   `json:"name"`
	Count int      `json:"count"` // notes having the property
	Types []string `json:"types"` // observed YAML value types: text, number, boolean, list, date, object, null
}

type PropertyValue struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

type PropertiesResponse struct {
	Properties []PropertyInfo  `json:"properties"`       // sorted by name
	Values     []PropertyValue `json:"values,omitempty"` // only when Name is set; sorted by path
}

// ---- tasks ----

type TasksRequest struct {
	Spaces   []string `json:"spaces,omitempty"`
	PathGlob string   `json:"path_glob,omitempty"`
	Status   string   `json:"status,omitempty"` // "todo", "done" or "" (all)
	Limit    int      `json:"limit,omitempty"`  // default 500, max 5000
}

type Task struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`   // 1-based
	Status string `json:"status"` // the character between the brackets, e.g. " ", "x", "/"
	Done   bool   `json:"done"`   // status is not a space
	Text   string `json:"text"`   // text after the checkbox
}

type TasksResponse struct {
	Tasks     []Task `json:"tasks"` // sorted by path, then line
	Total     int    `json:"total"`
	Truncated bool   `json:"truncated"`
}

// ---- history (git) ----

type HistoryRequest struct {
	Path  string `json:"path"`
	Limit int    `json:"limit,omitempty"` // default 20, max 200
}

type HistoryEntry struct {
	CommitInfo
	Change  string `json:"change"`             // A, M, D or R
	OldPath string `json:"old_path,omitempty"` // for renames
}

type HistoryResponse struct {
	Path    string         `json:"path"`
	Entries []HistoryEntry `json:"entries"` // newest first
}

type HistoryReadRequest struct {
	Path   string `json:"path"`
	Commit string `json:"commit"` // full or abbreviated hash
}

type HistoryReadResponse struct {
	Path    string `json:"path"`
	Commit  string `json:"commit"` // full hash
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
}

type HistoryDiffRequest struct {
	Path string `json:"path"`
	From string `json:"from"`         // commit
	To   string `json:"to,omitempty"` // commit; empty = current file content
}

type HistoryDiffResponse struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
	Diff string `json:"diff"` // unified diff
}

// ---- lint addition ----

// SuspiciousTag is a tag that probably was not meant as one, e.g. "#123）合入"
// where an issue number followed by CJK punctuation became a tag.
type SuspiciousTag struct {
	Tag    string   `json:"tag"`
	Paths  []string `json:"paths"`
	Reason string   `json:"reason"`
}

// Write op kinds added for properties and tasks.
const (
	OpPropSet    = "prop_set" // Path, SHA256, Name, Value
	OpPropRemove = "prop_rm"  // Path, SHA256, Name
	OpTask       = "task"     // Path, SHA256, Line, Status
)
