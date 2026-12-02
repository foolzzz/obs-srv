package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestAdminAccountValidation(t *testing.T) {
	old := AdminBcryptCost
	AdminBcryptCost = 4
	defer func() { AdminBcryptCost = old }()
	hash, err := HashAdminPassword("long enough password")
	if err != nil {
		t.Fatal(err)
	}
	base := "callers:\n  - {name: a, token_sha256: " + h1 + "}\n"
	tests := []struct {
		name, yaml, wantErr string
	}{
		{"ok", "admin_accounts:\n  - {name: admin, password_bcrypt: " + hash + ", must_change_password: true}\n", ""},
		{"two", "admin_accounts:\n  - {name: a, password_bcrypt: " + hash + "}\n  - {name: b, password_bcrypt: " + hash + "}\n", ""},
		{"bad name", "admin_accounts:\n  - {name: \"a b\", password_bcrypt: " + hash + "}\n", "invalid admin account name"},
		{"empty name", "admin_accounts:\n  - {name: \"\", password_bcrypt: " + hash + "}\n", "invalid admin account name"},
		{"duplicate", "admin_accounts:\n  - {name: a, password_bcrypt: " + hash + "}\n  - {name: a, password_bcrypt: " + hash + "}\n", "duplicate admin account"},
		{"not a hash", "admin_accounts:\n  - {name: a, password_bcrypt: not-a-hash}\n", "not a bcrypt hash"},
		{"missing hash", "admin_accounts:\n  - {name: a}\n", "not a bcrypt hash"},
		{"truncated hash", "admin_accounts:\n  - {name: a, password_bcrypt: \"" + hash[:30] + "\"}\n", "not a bcrypt hash"},
	}
	for _, tc := range tests {
		_, err := (&Config{ScanInterval: time.Second, ExternalQuiet: time.Second}).Parse([]byte(base + tc.yaml))
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestCheckNewAdminPassword(t *testing.T) {
	tests := []struct {
		old, pw string
		ok      bool
	}{
		{"", "exactly12char", true},
		{"", "elevenchars", false},
		{"x", strings.Repeat("é", 12), true}, // characters, not bytes
		{"", strings.Repeat("é", 11), false},
		{"same password!", "same password!", false},
		{"old password!!", "new password!!", true},
		{"", strings.Repeat("x", 72), true},
		{"", strings.Repeat("x", 73), false},
	}
	for _, tc := range tests {
		if err := CheckNewAdminPassword(tc.old, tc.pw); (err == nil) != tc.ok {
			t.Errorf("CheckNewAdminPassword(%q, %q) = %v, want ok=%v", tc.old, tc.pw, err, tc.ok)
		}
	}
}

// Emptying a credential list leaves the key behind, so a config that once had
// credentials is never taken for a fresh one.
func TestEmptiedCredentialListsKeepTheirKey(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	raw := "callers:\n  - {name: a, token_sha256: " + h1 + "}\nadmins:\n  - {name: root, sha256: " + h2 + ", expires: " + inDays(10) + "}\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := (&Config{ConfigFile: path, ScanInterval: time.Second, ExternalQuiet: time.Second}).Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.EditAdmins(func(a *[]Admin) error { *a = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if CredentialKeysAbsent(got) || !strings.Contains(string(got), "admins: []") {
		t.Errorf("the admins key was dropped:\n%s", got)
	}
	if !CredentialKeysAbsent([]byte("callers: []\n")) || !CredentialKeysAbsent(nil) {
		t.Error("a config without either key is fresh")
	}
	if CredentialKeysAbsent([]byte("admin_accounts: []\n")) {
		t.Error("an explicit empty admin_accounts is not fresh")
	}
}
