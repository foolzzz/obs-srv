// Package osearch implements Obsidian's search query language: a parser that
// turns a query string into an expression tree, and a matcher that evaluates
// the tree against one note.
//
// The package is independent of the index: callers describe a note with Doc.
package osearch

// Doc is the view of one markdown note the matcher needs.
type Doc struct {
	Path         string         // vault path, slash-separated; the file name is its last element
	Content      string         // whole file text, frontmatter included
	Lower        string         // optional lower-cased Content, to avoid recomputing it
	Frontmatter  map[string]any // may be nil
	Tags         []string       // frontmatter and inline tags, with or without '#'
	HeadingLines []int          // 1-based lines on which a heading starts, ascending
	Tasks        []Task         // checkbox items in document order
}

// Task is a checkbox list item.
type Task struct {
	Status string // the character between the brackets
	Text   string // text after the checkbox
}

// SyntaxError describes a malformed query. Pos is the 1-based character
// offset in the query where the problem was detected.
type SyntaxError struct {
	Pos int
	Msg string
}

func (e *SyntaxError) Error() string {
	return e.Msg + " (at position " + itoa(e.Pos) + ")"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for ; n > 0; n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	return string(b[i:])
}
