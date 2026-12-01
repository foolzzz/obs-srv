package store

import "testing"

func TestAppendUnderHeading(t *testing.T) {
	tests := []struct {
		name    string
		content string
		heading string
		text    string
		want    string
		found   bool
	}{
		{
			name:    "inserts after last non-blank line and keeps trailing blank lines",
			content: "# Plan\n\n## Tasks\n- a\n- b\n\n## Notes\nx\n",
			heading: "tasks", text: "- c\n",
			want:  "# Plan\n\n## Tasks\n- a\n- b\n- c\n\n## Notes\nx\n",
			found: true,
		},
		{
			name:    "section ends at heading of same or higher level only",
			content: "## A\ntext\n### Sub\nsub\n## B\nb\n",
			heading: "A", text: "more",
			want:  "## A\ntext\n### Sub\nsub\nmore\n## B\nb\n",
			found: true,
		},
		{
			name:    "empty section goes right after the heading",
			content: "## A\n\n## B\nb\n",
			heading: "A", text: "first\n",
			want:  "## A\nfirst\n\n## B\nb\n",
			found: true,
		},
		{
			name:    "last section without trailing newline",
			content: "## A\nlast line",
			heading: "A", text: "added\n",
			want:  "## A\nlast line\nadded\n",
			found: true,
		},
		{
			name:    "heading as last line without newline",
			content: "# Only",
			heading: "Only", text: "body",
			want:  "# Only\nbody\n",
			found: true,
		},
		{
			name:    "heading inside fenced code is ignored",
			content: "```\n## Fake\n```\n## Real\nx\n",
			heading: "Fake", text: "t\n",
			found: false,
		},
		{
			name:    "fenced code inside a section does not end it",
			content: "## A\n```\n# comment\n```\n## B\n",
			heading: "A", text: "t\n",
			want:  "## A\n```\n# comment\n```\nt\n## B\n",
			found: true,
		},
		{
			name:    "tilde fence needs a matching closer",
			content: "~~~\n## Fake\n```\n## Still fake\n~~~\n## Real\n",
			heading: "Still fake", text: "t\n",
			found: false,
		},
		{
			name:    "yaml comment in frontmatter is not a heading",
			content: "---\n# not a heading\n---\n# Real\nx\n",
			heading: "not a heading", text: "t\n",
			found: false,
		},
		{
			name:    "closing hashes and case are ignored; first match wins",
			content: "## Todo ##\na\n## TODO\nb\n",
			heading: "todo", text: "t\n",
			want:  "## Todo ##\na\nt\n## TODO\nb\n",
			found: true,
		},
		{
			name:    "hash without space is a tag, not a heading",
			content: "#tag\n## Real\n",
			heading: "tag", text: "t\n",
			found: false,
		},
		{
			name:    "crlf content",
			content: "## A\r\nx\r\n\r\n## B\r\n",
			heading: "A", text: "y\r\n",
			want:  "## A\r\nx\r\ny\r\n\r\n## B\r\n",
			found: true,
		},
		{
			name:    "chinese heading",
			content: "## 待办\n- 浇水\n\n## 完成\n",
			heading: "待办", text: "- 施肥\n",
			want:  "## 待办\n- 浇水\n- 施肥\n\n## 完成\n",
			found: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := appendUnderHeading(tt.content, tt.heading, tt.text)
			if ok != tt.found {
				t.Fatalf("found = %v, want %v", ok, tt.found)
			}
			if ok && got != tt.want {
				t.Fatalf("got %q\nwant %q", got, tt.want)
			}
		})
	}
}
