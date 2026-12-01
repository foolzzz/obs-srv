// Package vault holds filesystem-level helpers shared by the index and the
// store: path validation and file classification.
package vault

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// CleanPath validates a caller-supplied vault path and returns its clean,
// slash-separated form. It rejects absolute paths, "..", NUL bytes,
// backslashes and any hidden segment (".git", ".obsidian", ...). Hidden
// directories are never served or written.
func CleanPath(p string) (string, error) {
	if p == "" {
		return "", api.Errorf(api.CodeBadRequest, "empty path")
	}
	if strings.ContainsAny(p, "\x00\\") {
		return "", api.Errorf(api.CodeBadRequest, "invalid character in path %q", p)
	}
	if strings.HasPrefix(p, "/") {
		return "", api.Errorf(api.CodeBadRequest, "absolute path not allowed: %q", p)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return "", api.Errorf(api.CodeBadRequest, "path escapes the vault: %q", p)
		}
		if strings.HasPrefix(seg, ".") && seg != "." {
			return "", api.Errorf(api.CodeForbidden, "hidden path not allowed: %q", p)
		}
	}
	c := path.Clean(p)
	if c == "." || c == "" {
		return "", api.Errorf(api.CodeBadRequest, "path %q names the vault root", p)
	}
	return c, nil
}

// CheckInside verifies that root/rel, after resolving symlinks on the longest
// existing prefix, stays inside root. rel must already be clean.
func CheckInside(root, rel string) error {
	absRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	// Walk up to the longest existing ancestor.
	for {
		_, err := os.Lstat(p)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	if real != absRoot && !strings.HasPrefix(real, absRoot+string(filepath.Separator)) {
		return api.Errorf(api.CodeForbidden, "path %q resolves outside the vault", rel)
	}
	return nil
}

// IsHidden reports whether any segment of a slash path starts with ".".
func IsHidden(rel string) bool {
	for seg := range strings.SplitSeq(rel, "/") {
		if strings.HasPrefix(seg, ".") && seg != "." {
			return true
		}
	}
	return false
}

// WritableExt lists the extensions the service accepts for writes.
var WritableExt = map[string]bool{".md": true, ".canvas": true, ".base": true}

// IsMarkdown reports whether a path is a markdown note.
func IsMarkdown(rel string) bool { return strings.EqualFold(path.Ext(rel), ".md") }
