package config

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// AdminBcryptCost is the bcrypt cost of admin password hashes. A variable only
// so that tests can lower it.
var AdminBcryptCost = 12

// DefaultAdminName and DefaultAdminPassword are the account created on first
// start when no admin credential exists. It must change its password at the
// first login.
const (
	DefaultAdminName     = "admin"
	DefaultAdminPassword = "admin123"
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
// 12 characters, at most 72 bytes, not the default one, and different from
// old (which may be empty when there is no old password to compare with).
func CheckNewAdminPassword(old, pw string) error {
	switch {
	case utf8.RuneCountInString(pw) < MinAdminPassword:
		return fmt.Errorf("the new password must be at least %d characters", MinAdminPassword)
	case len(pw) > maxAdminPassword:
		return fmt.Errorf("the new password must be at most %d bytes", maxAdminPassword)
	case pw == DefaultAdminPassword:
		return errors.New("the new password must not be the default password")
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

// CheckAdminPassword reports whether pw matches the bcrypt hash.
func CheckAdminPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}
