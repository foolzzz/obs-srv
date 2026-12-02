package catalog

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	vaultNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	nameRE      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`) // users, keys, admin keys and accounts, spaces, flags
	hexRE       = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	bcryptRE    = regexp.MustCompile(`^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)
)

// Limits on free text.
const (
	maxDescription = 2000 // bytes
	maxLooseName   = 256  // bytes, for names imported from a legacy config
)

// MaxAdminKeyLifetime is how far ahead an admin key may expire.
const MaxAdminKeyLifetime = 365 * 24 * time.Hour

// RootSpace is the name of the fallback space of paths outside every prefix.
const RootSpace = "root"

// ValidVaultName reports whether s is a well-formed vault name.
func ValidVaultName(s string) bool { return vaultNameRE.MatchString(s) }

// ValidName reports whether s is a well-formed user, key, admin key, admin
// account or space name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// validLooseName is the rule of names imported from a legacy config: what the
// old config accepted (non-empty), within reason.
func validLooseName(s string) bool {
	return s != "" && len(s) <= maxLooseName && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func checkName(what, s string, loose bool) error {
	if loose {
		if !validLooseName(s) {
			return errf(Invalid, "invalid %s name %q", what, s)
		}
		return nil
	}
	if !ValidName(s) {
		return errf(Invalid, "invalid %s name %q (want letters, digits, '.', '_' and '-', 1 to 64 characters)", what, s)
	}
	return nil
}

func checkVaultName(s string) error {
	if !ValidVaultName(s) {
		return errf(Invalid, "invalid vault name %q (want lowercase letters, digits and '-', 1 to 32 characters, not starting with '-')", s)
	}
	return nil
}

func checkText(what, s string) error {
	if len(s) > maxDescription {
		return errf(Invalid, "%s is longer than %d bytes", what, maxDescription)
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return errf(Invalid, "%s is not valid text", what)
	}
	return nil
}

// normHash checks a SHA-256 in hex and returns it in lowercase.
func normHash(what, h string) (string, error) {
	if !hexRE.MatchString(h) {
		return "", errf(Invalid, "%s needs a 64-hex sha256", what)
	}
	return strings.ToLower(h), nil
}

// normPrefix checks a path prefix inside a vault and returns it with a
// trailing "/". "" stays "" (the fallback space).
func normPrefix(what, p string) (string, error) {
	if p == "" {
		return "", nil
	}
	bad := func(why string) error { return errf(Invalid, "%s %q %s", what, p, why) }
	if !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return "", bad("is not valid text")
	}
	if strings.Contains(p, `\`) {
		return "", bad(`must use "/" as separator`)
	}
	if strings.HasPrefix(p, "/") {
		return "", bad("must be relative to the vault")
	}
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" {
		return "", bad("is empty")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		switch {
		case seg == "":
			return "", bad("has an empty path segment")
		case seg == "." || seg == "..":
			return "", bad("must not contain '.' or '..' segments")
		}
	}
	if strings.HasPrefix(trimmed, ".") {
		return "", bad("must not start with '.': hidden directories are never served")
	}
	if len(p) > 512 {
		return "", bad("is too long")
	}
	return trimmed + "/", nil
}

// normSpace validates s and puts it in its stored form. loose accepts what a
// legacy config could hold (names, registered directories outside the prefix).
func normSpace(s Space, loose bool) (Space, error) {
	if err := checkName("space", s.Name, loose); err != nil {
		return s, err
	}
	var err error
	if s.Prefix, err = normPrefix("prefix", s.Prefix); err != nil {
		return s, err
	}
	if s.Name == RootSpace && s.Prefix != "" {
		return s, errf(Invalid, "the space name %q is reserved for the fallback space (empty prefix)", RootSpace)
	}
	switch s.Write {
	case "":
		s.Write = WriteAllow
	case WriteAllow, WriteFlag, WriteRegistered, WriteDeny:
	default:
		return s, errf(Invalid, "space %q: unknown write policy %q (want allow, flag, registered or deny)", s.Name, s.Write)
	}
	if s.Write == WriteFlag {
		if err := checkName("flag", s.Flag, false); err != nil {
			return s, errf(Invalid, "space %q: write policy flag needs a flag name (letters, digits, '.', '_' and '-')", s.Name)
		}
	} else if s.Flag != "" {
		if !loose {
			return s, errf(Invalid, "space %q: a flag is only used with write policy flag", s.Name)
		}
		s.Flag = "" // a legacy config could carry one; it never had an effect
	}
	if s.Write != WriteRegistered && len(s.Registered) > 0 {
		if !loose {
			return s, errf(Invalid, "space %q: registered directories are only used with write policy registered", s.Name)
		}
		s.Registered = nil
	}
	reg := make([]string, 0, len(s.Registered))
	seen := map[string]bool{}
	for _, r := range s.Registered {
		n, err := normPrefix("registered directory", r)
		if err != nil {
			return s, err
		}
		if n == "" {
			return s, errf(Invalid, "space %q: a registered directory must not be empty", s.Name)
		}
		if !loose && !strings.HasPrefix(strings.ToLower(n), strings.ToLower(s.Prefix)) {
			return s, errf(Invalid, "space %q: registered directory %q is not under the prefix %q", s.Name, n, s.Prefix)
		}
		if !seen[strings.ToLower(n)] {
			seen[strings.ToLower(n)] = true
			reg = append(reg, n)
		}
	}
	s.Registered = reg
	if err := checkText("description", s.Description); err != nil {
		return s, err
	}
	if len(s.CommitPrefix) > 64 || strings.ContainsFunc(s.CommitPrefix, unicode.IsControl) {
		return s, errf(Invalid, "space %q: commit prefix must be one line of at most 64 bytes", s.Name)
	}
	for _, f := range s.RequiredFields {
		if f == "" || len(f) > 128 || strings.ContainsFunc(f, unicode.IsControl) {
			return s, errf(Invalid, "space %q: invalid required field %q", s.Name, f)
		}
	}
	if s.StaleDays < 0 {
		return s, errf(Invalid, "space %q: stale days must not be negative", s.Name)
	}
	return s, nil
}

// ParseExpires parses an expiry: empty means never (nil), YYYY-MM-DD is
// midnight UTC at the start of that day, otherwise RFC 3339.
func ParseExpires(s string) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return &t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, errf(Invalid, "invalid expires %q (want YYYY-MM-DD or RFC 3339)", s)
	}
	t = t.UTC()
	return &t, nil
}

// ResolveDir returns dir as an absolute path with symlinks resolved. For a
// directory that does not exist yet, the deepest existing parent is resolved
// and the missing rest appended.
func ResolveDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	rest := ""
	for p := abs; ; {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return abs
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// contains reports whether dir, as resolved by ResolveDir, is p or one of its
// ancestors.
func contains(dir, p string) bool {
	rel, err := filepath.Rel(ResolveDir(dir), ResolveDir(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// DirsOverlap reports whether a and b, as resolved by ResolveDir, are the same
// directory or one contains the other.
func DirsOverlap(a, b string) bool {
	a, b = ResolveDir(a), ResolveDir(b)
	within := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}
