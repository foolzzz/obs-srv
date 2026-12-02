package api

import (
	"strings"
	"unicode"
)

// IsDotGitName reports whether one path component names a git directory, or
// would be taken for one by git on a file system that folds case, ignores
// trailing dots and vaults, shortens names (NTFS) or ignores some Unicode
// formatting characters (HFS+): ".git", ".GIT", ".git ", ".git.", "git~1",
// ".g‌it". An import must not carry such a component below the first
// one: git treats a nested directory with a .git inside as another
// repository, and a repository's config can name programs git then runs.
func IsDotGitName(part string) bool {
	p := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) { // zero-width and bidi controls
			return -1
		}
		return unicode.ToLower(r)
	}, part)
	p = strings.TrimRight(p, " .")
	return p == ".git" || p == "git~1"
}
