package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
)

// adminKeyEnv points the local commands at a fresh data directory (no seed)
// and returns it.
func adminKeyEnv(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	t.Setenv("OBS_DATA_DIR", dir)
	t.Setenv("OBS_VAULT_DIR", "")
	t.Setenv("OBS_SEED", filepath.Join(t.TempDir(), "no-seed.yaml"))
	t.Setenv("OBS_CONFIG", "")
	return dir
}

// load reads the catalog of dir.
func load(t *testing.T, dir string) (*catalog.Snapshot, []catalog.AuditEntry) {
	t.Helper()
	c, err := catalog.Open(context.Background(), catalog.Options{DataDir: dir, Logger: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s, err := c.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.ListAudit(context.Background(), 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	return s, a
}

func genKey(t *testing.T, args ...string) (key, name, expires, out string) {
	t.Helper()
	var buf bytes.Buffer
	if err := run("admin-key", nil, &buf, append([]string{"gen"}, args...)...); err != nil {
		t.Fatalf("admin-key gen %v: %v", args, err)
	}
	for _, l := range strings.Split(buf.String(), "\n") {
		k, v, _ := strings.Cut(l, ":")
		switch strings.TrimSpace(k) {
		case "key":
			key = strings.TrimSpace(v)
		case "name":
			name = strings.TrimSpace(v)
		case "expires":
			expires = strings.TrimSpace(v)
		}
	}
	return key, name, expires, buf.String()
}

func TestAdminKeyGenAndRevoke(t *testing.T) {
	dir := adminKeyEnv(t)
	key, name, exp, out := genKey(t, "--name", "ops")
	if name != "ops" || !strings.Contains(out, "shown once") {
		t.Errorf("output = %q", out)
	}
	s, _ := load(t, dir)
	if len(s.AdminKeys) != 1 || s.AdminKeys[0].Name != "ops" || s.AdminKeys[0].SHA256 != auth.HashToken(key) {
		t.Fatalf("admin keys = %+v", s.AdminKeys)
	}
	when, err := time.Parse(time.RFC3339, exp)
	if d := time.Until(when); err != nil || d < 89*24*time.Hour || d > 91*24*time.Hour {
		t.Errorf("default expiry %s is not about 90 days away", exp)
	}

	// The same name again replaces the entry.
	key2, _, _, _ := genKey(t, "--name", "ops", "--expires", "30d")
	if s, _ = load(t, dir); len(s.AdminKeys) != 1 || s.AdminKeys[0].SHA256 != auth.HashToken(key2) || key2 == key {
		t.Fatalf("admin keys after replace = %+v", s.AdminKeys)
	}
	genKey(t, "--name", "second", "--expires", time.Now().UTC().AddDate(0, 0, 200).Format("2006-01-02"))

	var buf bytes.Buffer
	if err := run("admin-key", nil, &buf, "revoke", "--name", "ops"); err != nil {
		t.Fatal(err)
	}
	s, audit := load(t, dir)
	if len(s.AdminKeys) != 1 || s.AdminKeys[0].Name != "second" {
		t.Fatalf("admin keys after revoke = %+v", s.AdminKeys)
	}
	if err := run("admin-key", nil, &buf, "revoke", "--name", "ops"); err == nil {
		t.Error("revoking a missing key succeeded")
	}

	// Every change is one audit row by local, with no key or hash in it.
	var got []string
	for _, a := range audit {
		got = append(got, a.Actor+"|"+a.Op+" "+a.Target)
		for _, secret := range []string{key, key2, auth.HashToken(key), auth.HashToken(key2)} {
			if strings.Contains(a.Detail, secret) || strings.Contains(a.Target, secret) {
				t.Errorf("audit leaks a key: %+v", a)
			}
		}
	}
	want := []string{"local|admin-key.revoke ops", "local|admin-key.gen second", "local|admin-key.gen ops", "local|admin-key.gen ops"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	raw, _ := os.ReadFile(filepath.Join(dir, catalog.FileName))
	if bytes.Contains(raw, []byte(key2)) {
		t.Error("the catalog holds a key")
	}
}

func TestAdminKeyGenRefusals(t *testing.T) {
	dir := adminKeyEnv(t)
	genKey(t, "--name", "keep")
	before, beforeAudit := load(t, dir)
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
		{"revoke missing", []string{"revoke", "--name", "nope"}},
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
			if now, a := load(t, dir); now.Hash != before.Hash || len(a) != len(beforeAudit) {
				t.Error("a refused command changed the catalog")
			}
		})
	}
}

func TestAdminExpires(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ in, want string }{
		{"90d", "2027-03-01T10:00:00Z"},
		{"365d", "2027-12-01T10:00:00Z"},
		{"2027-06-30", "2027-06-30T00:00:00Z"},
	} {
		got, err := adminExpires(tc.in, now)
		if err != nil || got.UTC().Format(time.RFC3339) != tc.want {
			t.Errorf("%s = %v %v, want %s", tc.in, got, err, tc.want)
		}
	}
}

// A local command does not import a seed: on a new catalog with a seed
// waiting it refuses and leaves the import (and the check of its vaults) to
// the server. Without a seed it runs.
func TestLocalCommandLeavesTheSeedToTheServer(t *testing.T) {
	dir := adminKeyEnv(t)
	seed := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(seed, []byte("callers:\n  - name: agent\n    token_sha256: \""+auth.HashToken("tok")+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBS_SEED", seed)
	var out bytes.Buffer
	err := run("admin-key", nil, &out, "gen", "--name", "ops")
	if err == nil || !strings.Contains(err.Error(), "start the server first") {
		t.Fatalf("err = %v", err)
	}
	if s, audit := load(t, dir); !s.Empty() || len(audit) != 0 {
		t.Fatalf("the refused command changed the catalog: %+v %v", s, audit)
	}
	t.Setenv("OBS_SEED", filepath.Join(t.TempDir(), "none.yaml"))
	genKey(t, "--name", "ops")
}

func TestAdminKeyDataDirFlag(t *testing.T) {
	adminKeyEnv(t)
	other := filepath.Join(t.TempDir(), "other")
	genKey(t, "--name", "ops", "--data-dir", other)
	if s, _ := load(t, other); len(s.AdminKeys) != 1 {
		t.Fatalf("admin keys in --data-dir = %+v", s.AdminKeys)
	}
}

func TestSeedCheck(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBS_DATA_DIR", filepath.Join(root, "data"))
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var out bytes.Buffer
	good := write("callers:\n  - name: agent\n    token_sha256: \"" + auth.HashToken("x") + "\"\ntimezone: UTC\n")
	if err := run("seed", nil, &out, "check", good); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok: 1 vaults, 4 spaces, 1 users, 1 keys") || !strings.Contains(out.String(), "set OBS_TZ") {
		t.Errorf("output = %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "data")); !os.IsNotExist(err) {
		t.Error("seed check created the data directory")
	}
	for name, body := range map[string]string{
		"old names":   "zones: []\n",
		"bad hash":    "callers:\n  - name: a\n    token_sha256: abc\n",
		"unknown key": "callerz: []\n",
	} {
		if err := run("seed", nil, &out, "check", write(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := run("seed", nil, &out, "check"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no file: %v", err)
	}
	if err := run("check-config", nil, &out, good); err == nil || !strings.Contains(err.Error(), "seed check") {
		t.Errorf("check-config: %v", err)
	}
}
