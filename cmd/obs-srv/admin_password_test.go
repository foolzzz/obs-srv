package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/config"
)

func lowCost(t *testing.T) {
	t.Helper()
	old := config.AdminBcryptCost
	config.AdminBcryptCost = 4
	t.Cleanup(func() { config.AdminBcryptCost = old })
}

func reset(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run("admin-password", strings.NewReader(stdin), &out, append([]string{"reset"}, args...)...)
	return out.String(), err
}

func accounts(t *testing.T) []config.AdminAccount {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.AdminAccounts
}

func TestAdminPasswordResetCreatesAndResets(t *testing.T) {
	lowCost(t)
	path := adminKeyEnv(t)
	initial := config.InitialPasswordPath(path)
	if err := os.WriteFile(initial, []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := reset(t, "first long password\n", "--name", "admin", "--stdin")
	if err != nil || !strings.Contains(out, "created admin account admin") {
		t.Fatalf("create: %q %v", out, err)
	}
	if _, err := os.Stat(initial); !os.IsNotExist(err) {
		t.Errorf("the initial password file survived the reset: %v", err)
	}
	a := accounts(t)
	if len(a) != 1 || a[0].Name != "admin" || a[0].MustChangePassword || !config.CheckAdminPassword(a[0].PasswordBcrypt, "first long password") {
		t.Fatalf("accounts = %+v", a)
	}
	// Reset an account that must change its password: the flag is cleared.
	a[0].MustChangePassword = true
	cfg, _ := config.Load()
	if _, err := cfg.TransactAdminAccounts(func(x *[]config.AdminAccount) error { *x = a; return nil }, config.Steps{}); err != nil {
		t.Fatal(err)
	}
	out, err = reset(t, "second long password\r\n", "--name", "admin", "--stdin", "--config", path)
	if err != nil || !strings.Contains(out, "reset the password of admin account admin") {
		t.Fatalf("reset: %q %v", out, err)
	}
	a = accounts(t)
	if len(a) != 1 || a[0].MustChangePassword || !config.CheckAdminPassword(a[0].PasswordBcrypt, "second long password") {
		t.Fatalf("accounts = %+v", a)
	}
	// Each change is one history commit by local; no password or hash in messages.
	log := gitOut(t, path, "log", "--format=%an|%s|%b")
	if !strings.Contains(log, "local|admin-password.reset admin|") || strings.Count(log, "admin-password.reset admin") != 2 {
		t.Errorf("history:\n%s", log)
	}
	for _, secret := range []string{"first long password", "second long password", a[0].PasswordBcrypt} {
		if strings.Contains(log, secret) || strings.Contains(out, secret) {
			t.Errorf("a secret reached the history or the output: %q", secret)
		}
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "long password") || !strings.Contains(string(raw), "# kept") {
		t.Errorf("config:\n%s", raw)
	}
}

func gitOut(t *testing.T, cfgPath string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dirOf(cfgPath)}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return string(b)
}

func dirOf(p string) string { return p[:strings.LastIndex(p, "/")] }

func TestAdminPasswordResetRules(t *testing.T) {
	lowCost(t)
	adminKeyEnv(t)
	tests := []struct {
		name, stdin string
		args        []string
		wantErr     string
	}{
		{"short", "elevenchars\n", []string{"--name", "admin", "--stdin"}, "at least 12"},
		{"no password", "", []string{"--name", "admin", "--stdin"}, "no password on stdin"},
		{"no name", "long enough password\n", []string{"--stdin"}, "--name is required"},
		{"bad name", "long enough password\n", []string{"--name", "a b", "--stdin"}, "--name is required"},
		{"extra argument", "long enough password\n", []string{"--name", "admin", "--stdin", "x"}, "unexpected argument"},
	}
	for _, tc := range tests {
		_, err := reset(t, tc.stdin, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
		}
	}
	if len(accounts(t)) != 0 {
		t.Error("a refused reset created an account")
	}
	if _, err := reset(t, ""); err != nil && !strings.Contains(err.Error(), "--name") {
		t.Errorf("no flags: %v", err)
	}
	var out bytes.Buffer
	if err := run("admin-password", nil, &out, "nope"); err == nil || !strings.Contains(err.Error(), "usage: obs-srv admin-password reset") {
		t.Errorf("unknown subcommand: %v", err)
	}
}

func TestAdminPasswordResetFromTheTerminalAsksTwice(t *testing.T) {
	lowCost(t)
	adminKeyEnv(t)
	var asked []string
	answers := []string{"typed long password", "typed long password"}
	old := terminalPassword
	t.Cleanup(func() { terminalPassword = old })
	terminalPassword = func(prompt string) (string, error) {
		asked = append(asked, prompt)
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	if _, err := reset(t, "", "--name", "ops"); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || !config.CheckAdminPassword(accounts(t)[0].PasswordBcrypt, "typed long password") {
		t.Errorf("asked %v, accounts %+v", asked, accounts(t))
	}
	// Two different entries change nothing.
	answers = []string{"typed long password", "typed other password"}
	if _, err := reset(t, "", "--name", "ops2"); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("mismatch: %v", err)
	}
	if len(accounts(t)) != 1 {
		t.Errorf("accounts = %+v", accounts(t))
	}
	// Without a terminal and without --stdin the command refuses.
	terminalPassword = old
	if _, err := reset(t, "", "--name", "ops"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Errorf("no terminal: %v", err)
	}
}
