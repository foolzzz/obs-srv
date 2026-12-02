package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// AdminBcryptCost is the bcrypt cost of admin password hashes. A variable only
// so that tests can lower it.
var AdminBcryptCost = 12

// DefaultAdminName is the account created on first start when no admin
// credential exists. Its random initial password is written to the
// catalog's initial password file, and it must be changed at the first login.
const DefaultAdminName = "admin"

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

// NewInitialPassword returns a random initial password: 32 URL-safe
// characters (192 bits).
func NewInitialPassword() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
