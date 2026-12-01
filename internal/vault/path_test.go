package vault

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestCleanPath(t *testing.T) {
	cases := []struct {
		in, want string
		code     api.ErrorCode
	}{
		{"a/b.md", "a/b.md", ""},
		{"a//b.md", "a/b.md", ""},
		{"./a.md", "a.md", ""},
		{"中文/笔记.md", "中文/笔记.md", ""},
		{"", "", api.CodeBadRequest},
		{"/etc/passwd", "", api.CodeBadRequest},
		{"a/../../x", "", api.CodeBadRequest},
		{"..", "", api.CodeBadRequest},
		{".git/config", "", api.CodeForbidden},
		{"a/.obsidian/x.json", "", api.CodeForbidden},
		{"a\\b.md", "", api.CodeBadRequest},
		{"a\x00.md", "", api.CodeBadRequest},
		{".", "", api.CodeBadRequest},
	}
	for _, c := range cases {
		got, err := CleanPath(c.in)
		if c.code == "" {
			if err != nil || got != c.want {
				t.Errorf("CleanPath(%q) = %q, %v; want %q", c.in, got, err, c.want)
			}
			continue
		}
		if !api.IsCode(err, c.code) {
			t.Errorf("CleanPath(%q) err = %v; want %s", c.in, err, c.code)
		}
	}
}

func TestCheckInside(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := CheckInside(root, "a/new.md"); err != nil {
		t.Errorf("inside: %v", err)
	}
	if err := CheckInside(root, "new/dir/x.md"); err != nil {
		t.Errorf("new dirs: %v", err)
	}
	if err := CheckInside(root, "escape/x.md"); !api.IsCode(err, api.CodeForbidden) {
		t.Errorf("symlink escape: %v", err)
	}
}
