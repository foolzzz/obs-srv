package store

import (
	"errors"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestPrependText(t *testing.T) {
	tests := []struct {
		name    string
		content string
		heading string
		text    string
		want    string
		found   bool
	}{
		{"no frontmatter goes to the very start", "first line\nsecond", "", "TOP", "TOP\nfirst line\nsecond", true},
		{"after the closing frontmatter fence", "---\nk: v\n---\n# H1\nline a", "", "TOP", "---\nk: v\n---\nTOP\n# H1\nline a", true},
		{"after a heading, case-insensitive", "# H1\nline a\n## H2\nline b", "h2", "UNDER", "# H1\nline a\n## H2\nUNDER\nline b", true},
		{"heading as the last line without newline", "# Only", "Only", "body", "# Only\nbody\n", true},
		{"frontmatter closing fence is the last line", "---\nk: v\n---", "", "body", "---\nk: v\n---\nbody\n", true},
		{"empty file", "", "", "x", "x\n", true},
		{"text keeps its own trailing newline", "a\n", "", "x\n", "x\na\n", true},
		{"multi-line text", "a\n", "", "x\ny", "x\ny\na\n", true},
		{"unknown heading", "# A\n", "B", "x", "", false},
		{"heading inside a code fence is ignored", "```\n# A\n```\n", "A", "x", "", false},
		{"CRLF file stays CRLF", "---\r\nk: v\r\n---\r\nbody\r\n", "", "TOP", "---\r\nk: v\r\n---\r\nTOP\r\nbody\r\n", true},
		{"CRLF file, multi-line LF text", "# A\r\nb\r\n", "A", "x\ny\n", "# A\r\nx\r\ny\r\nb\r\n", true},
		{"CRLF text into LF file is normalised", "a\n", "", "x\r\ny", "x\ny\na\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := prependText(tt.content, tt.heading, tt.text)
			if ok != tt.found || got != tt.want {
				t.Errorf("got (%q, %v), want (%q, %v)", got, ok, tt.want, tt.found)
			}
		})
	}
}

func TestApplyPrepend(t *testing.T) {
	e := newEnv(t, map[string]string{
		"n.md":    "---\nk: v\n---\n# H1\nline a\n## H2\nline b",
		"img.png": "x",
	})
	e.mustApply("c", "prepend twice",
		api.Op{Op: api.OpPrepend, Path: "n.md", Text: "TOP"},
		api.Op{Op: api.OpPrepend, Path: "n.md", Text: "UNDER-H2", Heading: "H2"},
	)
	want := "---\nk: v\n---\nTOP\n# H1\nline a\n## H2\nUNDER-H2\nline b"
	if got := e.read("n.md"); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}

	t.Run("combines with other ops in one batch", func(t *testing.T) {
		e.mustApply("c", "mixed",
			api.Op{Op: api.OpWrite, Path: "new.md", SHA256: ptr(""), Content: "body\n"},
			api.Op{Op: api.OpPrepend, Path: "new.md", Text: "head"},
			api.Op{Op: api.OpAppend, Path: "new.md", Text: "tail"},
		)
		if got := e.read("new.md"); got != "head\nbody\ntail\n" {
			t.Fatalf("content = %q", got)
		}
	})

	errCases := []struct {
		name string
		op   api.Op
		code api.ErrorCode
	}{
		{"missing file", api.Op{Op: api.OpPrepend, Path: "nope.md", Text: "x"}, api.CodeNotFound},
		{"missing heading", api.Op{Op: api.OpPrepend, Path: "n.md", Text: "x", Heading: "Zzz"}, api.CodeNotFound},
		{"non-markdown file", api.Op{Op: api.OpPrepend, Path: "img.png", Text: "x"}, api.CodeBadRequest},
	}
	for _, tt := range errCases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.apply("c", "bad", tt.op)
			var ae *api.Error
			if !errors.As(err, &ae) || ae.Code != tt.code {
				t.Fatalf("err = %v, want code %s", err, tt.code)
			}
		})
	}
}
