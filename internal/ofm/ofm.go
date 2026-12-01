// Package ofm parses Obsidian Flavored Markdown: frontmatter, wikilinks and
// embeds, headings, block ids and tags. It does not render.
package ofm

// Heading is an ATX/setext heading in the note body.
type Heading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"` // 1-based line in the whole file
}

// Block is a block id ("^id" at the end of a paragraph or list item).
type Block struct {
	ID   string `json:"id"`
	Line int    `json:"line"`
}

// Link is one wikilink or embed occurrence.
type Link struct {
	Line        int    // 1-based line in the whole file
	Start, End  int    // byte offsets of Raw in the file content (Raw == content[Start:End])
	Raw         string // exact source text, including the leading "!" for embeds
	Target      string // link path without fragment/alias, unescaped and trimmed; "" for [[#heading]]
	Fragment    string // text after '#', without the '#' (e.g. "Heading" or "^blockid")
	Alias       string // display text after '|'
	Embed       bool
	EscapedPipe bool // the alias separator was written as `\|` (wikilinks inside tables)
}

// Parsed is everything the index needs from one markdown file.
type Parsed struct {
	Frontmatter    map[string]any // nil when absent or invalid
	FrontmatterRaw string         // YAML between the --- fences, without fences
	FrontmatterErr string         // YAML parse error, if any; the note is still indexed
	BodyStart      int            // byte offset of the body (after the closing fence)
	Aliases        []string       // from frontmatter "aliases" (list or single string)
	Tags           []string       // frontmatter "tags" + inline #tags, without '#', deduped case-insensitively, first spelling wins
	Headings       []Heading
	Blocks         []Block
	Links          []Link // in document order; links inside code spans/blocks and frontmatter are excluded
}

// Parse parses one markdown file. It never fails: malformed input yields
// best-effort results plus FrontmatterErr.
func Parse(content []byte) Parsed {
	panic("ofm.Parse: not implemented")
}

// SplitTarget splits the inside of a wikilink ("dir/note#frag|alias", with
// `\|` tolerated) into target, fragment, alias and whether the pipe was escaped.
// Exposed so link texts given by callers resolve the same way as parsed links.
func SplitTarget(inner string) (target, fragment, alias string, escapedPipe bool) {
	panic("ofm.SplitTarget: not implemented")
}
