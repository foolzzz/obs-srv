package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
)

func adminKeyEnv(t *testing.T) (cfgPath string) {
	t.Helper()
	cfgPath = filepath.Join(t.TempDir(), "etc", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# kept\ncallers:\n  - {name: a, token_sha256: " + strings.Repeat("0", 64) + "}\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBS_CONFIG", cfgPath)
	t.Setenv("OBS_VAULT_DIR", t.TempDir())
	return cfgPath
}

func genKey(t *testing.T, args ...string) (key, name, expires, out string) {
	t.Helper()
	var buf bytes.Buffer
	if err := run("admin-key", nil, &buf, append([]string{"gen"}, args...)...); err != nil {
		t.Fatalf("gen %v: %v", args, err)
	}
	out = buf.String()
	m := regexp.MustCompile(`(?m)^key:\s+(obs_[A-Za-z0-9_-]{43})\nname:\s+(\S+)\nexpires:\s+(\S+)\n`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("unexpected output %q", out)
	}
	return m[1], m[2], m[3], out
}

func loadAdmins(t *testing.T, path string) []config.Admin {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Admins
}

func TestAdminKeyGenAndRevoke(t *testing.T) {
	path := adminKeyEnv(t)
	key, name, exp, out := genKey(t, "--name", "ops")
	if name != "ops" || !strings.Contains(out, "shown once") {
		t.Errorf("output = %q", out)
	}
	admins := loadAdmins(t, path)
	if len(admins) != 1 || admins[0].Name != "ops" || admins[0].SHA256 != auth.HashToken(key) {
		t.Fatalf("admins = %+v", admins)
	}
	when, err := time.Parse(time.RFC3339, exp)
	if d := time.Until(when); err != nil || d < 89*24*time.Hour || d > 91*24*time.Hour {
		t.Errorf("default expiry %s is not about 90 days away", exp)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), key) || !strings.Contains(string(raw), "# kept") {
		t.Errorf("config holds the key or lost its comments:\n%s", raw)
	}

	// The same name again replaces the entry.
	key2, _, _, _ := genKey(t, "--name", "ops", "--expires", "30d")
	admins = loadAdmins(t, path)
	if len(admins) != 1 || admins[0].SHA256 != auth.HashToken(key2) || key2 == key {
		t.Fatalf("admins after replace = %+v", admins)
	}
	genKey(t, "--name", "second", "--expires", time.Now().UTC().AddDate(0, 0, 200).Format("2006-01-02"))
	if n := len(loadAdmins(t, path)); n != 2 {
		t.Fatalf("admins = %d", n)
	}

	// Every change is one commit by "local", with no key or hash in it.
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", filepath.Dir(path), "-c", "safe.directory=*"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	log := git("log", "--format=%an|%s")
	for _, want := range []string{"local|admin-key.gen ops", "local|admin-key.gen second", "local|snapshot config.yaml"} {
		if !strings.Contains(log, want) {
			t.Errorf("history lacks %q:\n%s", want, log)
		}
	}
	if msgs := git("log", "--format=%B"); strings.Contains(msgs, key) || strings.Contains(msgs, key2) || strings.Contains(msgs, auth.HashToken(key2)) {
		t.Errorf("commit messages leak a key:\n%s", msgs)
	}
	if strings.Contains(git("log", "-p"), key2) {
		t.Error("history contains a key")
	}

	var buf bytes.Buffer
	if err := run("admin-key", nil, &buf, "revoke", "--name", "ops"); err != nil {
		t.Fatal(err)
	}
	if admins = loadAdmins(t, path); len(admins) != 1 || admins[0].Name != "second" {
		t.Fatalf("admins after revoke = %+v", admins)
	}
	if !strings.Contains(git("log", "--format=%an|%s", "-1"), "local|admin-key.revoke ops") {
		t.Error("revoke was not committed")
	}
	if err := run("admin-key", nil, &buf, "revoke", "--name", "ops"); err == nil {
		t.Error("revoking a missing key succeeded")
	}
}

func TestAdminKeyGenRefusals(t *testing.T) {
	path := adminKeyEnv(t)
	before, _ := os.ReadFile(path)
	tests := []struct {
		name string
		args []string
	}{
		{"no subcommand", nil},
		{"unknown subcommand", []string{"list"}},
		{"no name", []string{"gen"}},
		{"bad name", []string{"gen", "--name", "a b"}},
		{"more than a year", []string{"gen", "--name", "x", "--expires", "366d"}},
		{"date more than a year", []string{"gen", "--name", "x", "--expires", time.Now().AddDate(2, 0, 0).Format("2006-01-02")}},
		{"in the past", []string{"gen", "--name", "x", "--expires", "2020-01-01"}},
		{"zero days", []string{"gen", "--name", "x", "--expires", "0d"}},
		{"garbage", []string{"gen", "--name", "x", "--expires", "soon"}},
		{"stray argument", []string{"gen", "--name", "x", "extra"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run("admin-key", nil, &out, tc.args...); err == nil {
				t.Fatalf("accepted; output %q", out.String())
			}
			if out.Len() != 0 {
				t.Errorf("printed something on failure: %q", out.String())
			}
			if now, _ := os.ReadFile(path); !bytes.Equal(now, before) {
				t.Errorf("config changed:\n%s", now)
			}
		})
	}
}

func TestAdminExpires(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if got, err := adminExpires("90d", now); err != nil || got != "2027-03-01T10:00:00Z" {
		t.Errorf("90d = %q %v", got, err)
	}
	if got, err := adminExpires("365d", now); err != nil || got != "2027-12-01T10:00:00Z" {
		t.Errorf("365d = %q %v", got, err)
	}
	if got, err := adminExpires("2027-06-30", now); err != nil || got != "2027-06-30" {
		t.Errorf("date = %q %v", got, err)
	}
}

func TestCheckConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBS_VAULT_DIR", root)
	hash := strings.Repeat("a", 64)
	write := func(dir, body string) string {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tests := []struct {
		name, dir, body, wantErr string
	}{
		{"valid", filepath.Join(root, ".obs-srv"), "spaces:\n  - {name: default}\ncallers:\n  - {name: c, token_sha256: " + hash + "}\n", ""},
		{"callers without a default space", filepath.Join(root, ".obs-srv"), "spaces:\n  - {name: notes}\ncallers:\n  - {name: c, token_sha256: " + hash + "}\n", `"default"`},
		{"an old seed without spaces holds the config inside the vault", filepath.Join(root, ".obs-srv"), "callers:\n  - {name: c, token_sha256: " + hash + "}\n", "lies inside space"},
		{"bad yaml", filepath.Join(root, ".obs-srv"), "callers: [\n", "parse config"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := write(tc.dir, tc.body)
			var out bytes.Buffer
			err := run("check-config", nil, &out, p)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
	// No side effects: nothing was created next to the vault.
	if entries, _ := os.ReadDir(root); len(entries) != 1 || entries[0].Name() != ".obs-srv" {
		t.Errorf("check-config touched the vault dir: %v", entries)
	}
	var out bytes.Buffer
	if err := run("check-config", nil, &out); err == nil {
		t.Error("check-config without a file succeeded")
	}
	if err := run("check-config", nil, &out, filepath.Join(root, "missing.yaml")); err == nil {
		t.Error("check-config on a missing file succeeded")
	}
}

// --config names the file to edit, so the command works on the host against a
// mounted config directory without OBS_CONFIG pointing anywhere.
func TestAdminKeyConfigFlag(t *testing.T) {
	path := adminKeyEnv(t)
	t.Setenv("OBS_CONFIG", filepath.Join(t.TempDir(), "does-not-exist.yaml"))
	var out bytes.Buffer
	if err := run("admin-key", nil, &out, "gen", "--name", "host"); err == nil {
		t.Fatal("gen without OBS_CONFIG or --config found a config")
	}
	if err := run("admin-key", nil, &out, "gen", "--name", "host", "--config", path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBS_CONFIG", path)
	if a := loadAdmins(t, path); len(a) != 1 || a[0].Name != "host" {
		t.Fatalf("admins = %+v", a)
	}
	t.Setenv("OBS_CONFIG", filepath.Join(t.TempDir(), "does-not-exist.yaml"))
	if err := run("admin-key", nil, &out, "revoke", "--name", "host", "--config", path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBS_CONFIG", path)
	if a := loadAdmins(t, path); len(a) != 0 {
		t.Fatalf("admins after revoke = %+v", a)
	}
	// A relative path works too.
	t.Chdir(filepath.Dir(path))
	if err := run("admin-key", nil, &out, "gen", "--name", "rel", "--config", "config.yaml"); err != nil {
		t.Fatal(err)
	}
}
