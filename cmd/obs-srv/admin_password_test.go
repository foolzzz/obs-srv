package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/catalog"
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

func accounts(t *testing.T) []catalog.AdminAccount {
	t.Helper()
	s, _ := load(t, os.Getenv("OBS_DATA_DIR"))
	return s.AdminAccounts
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestAdminPasswordResetCreatesAndResets(t *testing.T) {
	lowCost(t)
	dir := adminKeyEnv(t)
	// The server's initial account, with its password file.
	c, err := catalog.Open(context.Background(), catalog.Options{DataDir: dir, Logger: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := config.HashAdminPassword("initial password")
	if created, err := c.EnsureInitialAdmin(context.Background(), "admin", "initial password", hash); err != nil || !created {
		t.Fatal(created, err)
	}
	initial := c.InitialPasswordPath()
	c.Close()

	out, err := reset(t, "first long password\n", "--name", "ops", "--stdin")
	if err != nil || !strings.Contains(out, "created admin account ops") {
		t.Fatalf("create: %q %v", out, err)
	}
	if _, err := os.Stat(initial); err != nil {
		t.Errorf("resetting another account removed the initial password file: %v", err)
	}
	// Resetting the initial account clears must_change_password and removes the file.
	out, err = reset(t, "second long password\r\n", "--name", "admin", "--stdin", "--data-dir", dir)
	if err != nil || !strings.Contains(out, "reset the password of admin account admin") {
		t.Fatalf("reset: %q %v", out, err)
	}
	if _, err := os.Stat(initial); !os.IsNotExist(err) {
		t.Errorf("the initial password file survived the reset: %v", err)
	}
	a := accounts(t)
	if len(a) != 2 || a[0].Name != "admin" || a[0].MustChangePassword || !config.CheckAdminPassword(a[0].PasswordBcrypt, "second long password") ||
		!config.CheckAdminPassword(a[1].PasswordBcrypt, "first long password") {
		t.Fatalf("accounts = %+v", a)
	}
	// Each change is one audit row by local; no password or hash in it.
	_, audit := load(t, dir)
	var ops []string
	for _, e := range audit {
		ops = append(ops, e.Actor+"|"+e.Op+" "+e.Target)
		for _, secret := range []string{"first long password", "second long password", a[0].PasswordBcrypt, a[1].PasswordBcrypt} {
			if strings.Contains(e.Detail, secret) || strings.Contains(out, secret) {
				t.Errorf("a secret reached the audit or the output: %q", secret)
			}
		}
	}
	if got := strings.Join(ops, ","); got != "local|admin-password.reset admin,local|admin-password.reset ops,local|admin-account.initial admin" {
		t.Errorf("audit = %s", got)
	}
}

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
