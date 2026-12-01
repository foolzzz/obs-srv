package api

// Routes for word counts, templates, daily notes and Bases. All are JSON POST.
const (
	PathWordCount    = "/v1/wordcount"
	PathTemplates    = "/v1/templates"
	PathTemplateRead = "/v1/templates/read"
	PathDaily        = "/v1/daily"
	PathBases        = "/v1/bases"
	PathBaseViews    = "/v1/bases/views"
	PathBaseQuery    = "/v1/bases/query"
)

// OpPrepend inserts Text at the start of the note body (after frontmatter),
// or right after the heading line of Heading's section. No sha256 needed.
const OpPrepend = "prepend"

// ---- word count ----

type WordCountRequest struct {
	Path string `json:"path"` // vault path or link text
	From string `json:"from,omitempty"`
}

type WordCountResponse struct {
	Path       string `json:"path"`
	Words      int    `json:"words"`
	Characters int    `json:"characters"`
}

// ---- templates ----

type TemplatesRequest struct{}

type TemplatesResponse struct {
	Folder    string   `json:"folder"`    // templates folder from the vault's Templates settings; "" when not configured
	Templates []string `json:"templates"` // template names (file names without .md), sorted
}

type TemplateReadRequest struct {
	Name    string `json:"name"`              // template name (without .md)
	Resolve bool   `json:"resolve,omitempty"` // replace {{title}}, {{date}}, {{time}} and their :FORMAT forms
	Title   string `json:"title,omitempty"`   // value for {{title}}
	Date    string `json:"date,omitempty"`    // RFC 3339 time or YYYY-MM-DD used for {{date}}/{{time}}; empty = now in the server's time zone
}

type TemplateReadResponse struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ---- daily notes ----

type DailyRequest struct {
	Date string `json:"date,omitempty"` // YYYY-MM-DD; empty = today in the server's time zone
}

type DailyResponse struct {
	Date     string `json:"date"` // YYYY-MM-DD
	Path     string `json:"path"` // from the vault's Daily notes settings (folder + date format)
	Exists   bool   `json:"exists"`
	Template string `json:"template"` // resolved template content to use when creating the note; "" when no template is configured
}

// ---- Bases ----

type BasesRequest struct{}

type BaseViewsRequest struct {
	Path string `json:"path"` // .base file
}

type BaseView struct {
	Name string `json:"name"`
	Type string `json:"type"` // table, cards, list, ...
}

type BaseViewsResponse struct {
	Path  string     `json:"path"`
	Views []BaseView `json:"views"`
}

type BaseQueryRequest struct {
	Path string `json:"path"`           // .base file
	View string `json:"view,omitempty"` // view name; empty = first view
}

type BaseRow struct {
	Path   string         `json:"path"`   // the note this row is about
	Values map[string]any `json:"values"` // column -> value
}

type BaseQueryResponse struct {
	Path    string    `json:"path"`
	View    string    `json:"view"`
	Columns []string  `json:"columns"` // e.g. "file.name", "note.status", "formula.x"
	Rows    []BaseRow `json:"rows"`
}
