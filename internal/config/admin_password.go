package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

// AdminBcryptCost is the bcrypt cost of admin password hashes. A variable only
// so that tests can lower it.
var AdminBcryptCost = 12

// DefaultAdminName is the account created on first start when no admin
// credential exists. Its random initial password is written to
// InitialPasswordFileName next to the config file, and it must be changed at
// the first login.
const (
	DefaultAdminName        = "admin"
	InitialPasswordFileName = "initial-admin-password"
)

// Password length limits: bcrypt only looks at the first 72 bytes.
const (
	MinAdminPassword = 12
	maxAdminPassword = 72
)

// HashAdminPassword returns the bcrypt hash of pw.
func HashAdminPassword(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), AdminBcryptCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// CheckNewAdminPassword applies the rules for a new admin password: at least
// 12 characters, at most 72 bytes, and different from old (which may be empty when there is no old password to compare with).
func CheckNewAdminPassword(old, pw string) error {
	switch {
	case utf8.RuneCountInString(pw) < MinAdminPassword:
		return fmt.Errorf("the new password must be at least %d characters", MinAdminPassword)
	case len(pw) > maxAdminPassword:
		return fmt.Errorf("the new password must be at most %d bytes", maxAdminPassword)
	case old != "" && pw == old:
		return errors.New("the new password must differ from the old one")
	}
	return nil
}

// ValidAdminHash reports whether h is a bcrypt hash.
func ValidAdminHash(h string) bool {
	_, err := bcrypt.Cost([]byte(h))
	return err == nil
}

// MaxAdminPasswordBytes is how much of a password bcrypt reads.
const MaxAdminPasswordBytes = maxAdminPassword

// CheckAdminPassword reports whether pw matches the bcrypt hash. A password
// longer than bcrypt reads (72 bytes) never matches: the bytes past 72 would
// otherwise be ignored.
func CheckAdminPassword(hash, pw string) bool {
	if len(pw) > maxAdminPassword {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// CredentialKeysAbsent reports whether the config file text has neither an
// "admins" nor an "admin_accounts" key: a truly fresh config. An explicit empty
// list (what the local commands leave behind when the last credential is
// removed) is not fresh, so the default account does not come back.
func CredentialKeysAbsent(raw []byte) bool {
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil {
		return false
	}
	_, a := top["admins"]
	_, b := top["admin_accounts"]
	return !a && !b
}

// NewInitialPassword returns a random initial password: 32 URL-safe
// characters (192 bits).
func NewInitialPassword() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// InitialPasswordPath is where the initial admin password is written: next
// to the (real) config file, outside the config history, which stages the
// config file only.
func InitialPasswordPath(configFile string) string {
	if real, err := filepath.EvalSymlinks(configFile); err == nil {
		configFile = real
	}
	return filepath.Join(filepath.Dir(configFile), InitialPasswordFileName)
}

// WriteInitialPassword writes pw to the initial-password file, mode 0600,
// atomically, and returns its path.
func WriteInitialPassword(configFile, pw string) (string, error) {
	path := InitialPasswordPath(configFile)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".initial-*.tmp")
	if err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := tmp.WriteString(pw + "\n"); err != nil {
		tmp.Close()
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return path, nil
}

// RemoveInitialPassword deletes the initial-password file; a missing file is
// fine. It is called once the password has been changed.
func RemoveInitialPassword(configFile string) {
	_ = os.Remove(InitialPasswordPath(configFile))
}
