package ofm

import (
	"reflect"
	"testing"
)

func TestParseTasks(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Task
	}{
		{"open and done", "- [ ] one\n- [x] two\n", []Task{{1, " ", "one"}, {2, "x", "two"}}},
		{"all bullet and ordered markers", "* [ ] a\n+ [ ] b\n1. [ ] c\n2) [ ] d\n", []Task{{1, " ", "a"}, {2, " ", "b"}, {3, " ", "c"}, {4, " ", "d"}}},
		{"custom status characters", "- [/] part\n- [-] dropped\n- [X] big\n- [话] cjk\n", []Task{{1, "/", "part"}, {2, "-", "dropped"}, {3, "X", "big"}, {4, "话", "cjk"}}},
		{"nested and indented", "- [ ] top\n  - [x] child\n\t- [ ] tabbed\n", []Task{{1, " ", "top"}, {2, "x", "child"}, {3, " ", "tabbed"}}},
		{"blockquote markers", "> - [ ] quoted\n> > - [x] deep\n>- [ ] tight\n", []Task{{1, " ", "quoted"}, {2, "x", "deep"}, {3, " ", "tight"}}},
		{"empty text at end of line", "- [ ]\n- [x] \n", []Task{{1, " ", ""}, {2, "x", ""}}},
		{"text is trimmed", "- [ ]   spaced out   \n", []Task{{1, " ", "spaced out"}}},
		{"crlf line endings", "- [ ] one\r\n- [x] two\r\n", []Task{{1, " ", "one"}, {2, "x", "two"}}},
		{"fenced code is skipped", "- [ ] before\n```\n- [ ] inside\n```\n~~~\n- [x] tilde\n~~~\n- [ ] after\n", []Task{{1, " ", "before"}, {8, " ", "after"}}},
		{"indented code block is skipped", "para\n\n    - [ ] code\n\n- [ ] real\n", []Task{{5, " ", "real"}}},
		{"frontmatter is skipped", "---\n- [ ] yaml\n---\n- [ ] body\n", []Task{{4, " ", "body"}}},
		{"not tasks", "- [] empty\n- [xx] two chars\n-[ ] no space\n- [ ]x glued\n[ ] no bullet\n- [ ] \n- text [ ] later\n- [link](u)\n", []Task{{6, " ", ""}}},
		{"no tasks", "# Title\n\nplain\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse([]byte(tt.in)).Tasks
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse(%q).Tasks = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}
