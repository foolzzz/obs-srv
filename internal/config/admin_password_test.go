package config

import (
	"strings"
	"testing"
)

func TestCheckNewAdminPassword(t *testing.T) {
	const (
		minMsg  = "at least 12 characters"
		maxMsg  = "at most 72 bytes"
		diffMsg = "must differ from the old one"
	)
	cjk12 := strings.Repeat("密", 12) // 12 runes, 36 bytes
	cjk11 := strings.Repeat("密", 11)
	// 71 ASCII bytes plus a 3-byte rune: the rune starts at byte 72 and ends
	// at byte 74, so it crosses the 72-byte limit.
	crossing := strings.Repeat("a", 71) + "密"
	// 69 ASCII bytes plus one 3-byte rune is exactly 72 bytes.
	exact72Multibyte := strings.Repeat("a", 69) + "密"
	// 24 runes of 3 bytes: 72 bytes exactly, 24 characters.
	cjk24 := strings.Repeat("密", 24)

	tests := []struct {
		name     string
		old, new string
		wantMsg  string // empty: accepted
	}{
		{"empty", "", "", minMsg},
		{"11 ASCII characters", "", strings.Repeat("a", 11), minMsg},
		{"12 ASCII characters", "", strings.Repeat("a", 12), ""},
		{"11 CJK characters", "", cjk11, minMsg},
		{"12 CJK characters (36 bytes)", "", cjk12, ""},
		{"72 ASCII bytes", "", strings.Repeat("a", 72), ""},
		{"73 ASCII bytes", "", strings.Repeat("a", 73), maxMsg},
		{"72 bytes ending in a multibyte character", "", exact72Multibyte, ""},
		{"multibyte character crossing byte 72", "", crossing, maxMsg},
		{"24 CJK characters are exactly 72 bytes", "", cjk24, ""},
		{"25 CJK characters are 75 bytes", "", cjk24 + "密", maxMsg},
		{"same as old", "correct horse battery", "correct horse battery", diffMsg},
		{"different from old", "correct horse battery", "correct horse batterz", ""},
		{"empty old is allowed", "", "correct horse battery", ""},
		{"empty old with a short new password", "", "short", minMsg},
		{"case differs from old", "Correct horse battery", "correct horse battery", ""},
		// Order of the rules when several apply: length, then size, then
		// equality.
		{"too short and same as old", "short", "short", minMsg},
		{"too long and same as old", strings.Repeat("a", 73), strings.Repeat("a", 73), maxMsg},
		{"one CJK character is too short despite 3 bytes", "", "密", minMsg},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckNewAdminPassword(tc.old, tc.new)
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("CheckNewAdminPassword = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("CheckNewAdminPassword = %v, want an error containing %q", err, tc.wantMsg)
			}
		})
	}
}

func TestMinAdminPasswordIs12(t *testing.T) {
	if MinAdminPassword != 12 || MaxAdminPasswordBytes != 72 {
		t.Fatalf("limits changed: min %d, max %d bytes", MinAdminPassword, MaxAdminPasswordBytes)
	}
}

func TestCheckAdminPassword(t *testing.T) {
	old := AdminBcryptCost
	AdminBcryptCost = 4 // the lowest cost; the tests only need a valid hash
	t.Cleanup(func() { AdminBcryptCost = old })

	pw72 := strings.Repeat("a", 72)
	hash := func(pw string) string {
		t.Helper()
		h, err := HashAdminPassword(pw)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := hash("correct horse battery")
	h72 := hash(pw72)

	tests := []struct {
		name, hash, pw string
		want           bool
	}{
		{"correct password", h, "correct horse battery", true},
		{"wrong password", h, "correct horse batterz", false},
		{"empty password", h, "", false},
		{"72 byte password matches its hash", h72, pw72, true},
		// bcrypt alone would accept this: it ignores everything past byte 72.
		{"73 bytes whose first 72 are the right password", h72, pw72 + "b", false},
		{"much longer, same first 72 bytes", h72, pw72 + strings.Repeat("z", 100), false},
		{"not a hash", "not a bcrypt hash", "correct horse battery", false},
		{"empty hash", "", "correct horse battery", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckAdminPassword(tc.hash, tc.pw); got != tc.want {
				t.Fatalf("CheckAdminPassword = %v, want %v", got, tc.want)
			}
		})
	}
}
