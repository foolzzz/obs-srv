package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const hash = "0000000000000000000000000000000000000000000000000000000000000000"

func TestLoad(t *testing.T) {
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - name: a\n    token_sha256: "+hash+"\n"))
	t.Setenv("OBS_READONLY", "true")
	t.Setenv("OBS_SCAN_INTERVAL", "5s")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ReadOnly || c.ScanInterval.Seconds() != 5 || c.VaultDir != DefaultVaultDir || len(c.Zones) == 0 ||
		c.MaxReadBytes != DefaultMaxReadBytes || c.ExternalAuthor != "external" {
		t.Errorf("unexpected config: %+v", c)
	}
	if c.CallerHashes()["a"] != hash {
		t.Error("caller hash missing")
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]string{
		"no callers": "callers: []\n",
		"short hash": "callers:\n  - name: a\n    token_sha256: abc\n",
		"duplicate":  "callers:\n  - {name: a, token_sha256: " + hash + "}\n  - {name: a, token_sha256: " + hash + "}\n",
		"bad yaml":   "callers: [\n",
	}
	for name, body := range cases {
		t.Setenv("OBS_CONFIG", write(t, body))
		if _, err := Load(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	t.Setenv("OBS_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Errorf("missing file: %v", err)
	}
}

func baseCfg() *Config {
	return &Config{VaultDir: "/vault", ScanInterval: DefaultScanInterval, ExternalQuiet: DefaultExternalQuiet}
}

func TestParseValidation(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("b", 64)
	key := func(name, h, spaces string) string {
		return "{name: " + name + ", sha256: " + h + ", spaces: [" + spaces + "]}"
	}
	users := func(keys ...string) string {
		return "users:\n  - name: alice\n    keys:\n      - " + strings.Join(keys, "\n      - ") + "\n"
	}
	sp := "spaces:\n  - {name: a}\n  - {name: b}\n  - {name: default}\n"
	tests := []struct {
		name string
		yaml string
		err  string // substring; empty = valid
	}{
		{"valid", sp + users(key("k", h1, "a, b")), ""},
		{"valid with expiry", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", spaces: [a], expires: 2027-06-30}\n", ""},
		{"valid rfc3339 expiry", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", spaces: [a], expires: \"2027-06-30T10:00:00+02:00\"}\n", ""},
		{"space name uppercase", "spaces:\n  - {name: Bad}\n" + users(key("k", h1, "Bad")), "invalid space name"},
		{"space name leading dash", "spaces:\n  - {name: -x}\n" + users(key("k", h1, "-x")), "invalid space name"},
		{"space name too long", "spaces:\n  - {name: " + strings.Repeat("a", 33) + "}\n" + users(key("k", h1, "a")), "invalid space name"},
		{"duplicate space", "spaces:\n  - {name: a}\n  - {name: a, dir: /other}\n" + users(key("k", h1, "a")), "duplicate space"},
		{"user name with a slash", "spaces:\n  - {name: a}\nusers:\n  - name: a/b\n    keys:\n      - " + key("k", h1, "a") + "\n", "invalid user name"},
		{"duplicate user", sp + "users:\n  - {name: u, keys: [" + key("k", h1, "a") + "]}\n  - {name: u, keys: [" + key("k", h2, "a") + "]}\n", "duplicate"},
		{"invalid key name", sp + users(key("bad name", h1, "a")), "invalid key name"},
		{"duplicate key in one user", sp + users(key("k", h1, "a"), key("k", h2, "a")), "duplicate key"},
		{"same key name under two users", sp + "users:\n  - {name: u, keys: [" + key("k", h1, "a") + "]}\n  - {name: v, keys: [" + key("k", h2, "a") + "]}\n", ""},
		{"key bound to an unknown space", sp + users(key("k", h1, "zzz")), "unknown space"},
		{"key bound to no space", sp + users(key("k", h1, "")), "no space"},
		{"short hash", sp + users(key("k", "abc", "a")), "64-hex"},
		{"non-hex hash", sp + users(key("k", strings.Repeat("g", 64), "a")), "64-hex"},
		{"duplicate hash", sp + users(key("k1", h1, "a"), key("k2", h1, "a")), "same sha256"},
		{"duplicate hash differing in case", sp + users(key("k1", h1, "a"), key("k2", strings.ToUpper(h1), "a")), "same sha256"},
		{"bad expires", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", spaces: [a], expires: tomorrow}\n", "invalid expires"},
		{"nested dirs", "spaces:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/x/y}\n" + users(key("k", h1, "a")), "nested"},
		{"equal dirs", "spaces:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/x/}\n" + users(key("k", h1, "a")), "nested"},
		{"sibling dirs are fine", "spaces:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/xy}\n" + users(key("k", h1, "a")), ""},
		{"no keys at all", sp, "at least one"},
		{"legacy callers only", "callers:\n  - {name: c, token_sha256: " + h1 + "}\n", ""},
		{"callers and users coexist", sp + "callers:\n  - {name: c, token_sha256: " + h1 + "}\n" + users(key("k", h2, "a")), ""},
		{"callers without a default space", "spaces:\n  - {name: a}\ncallers:\n  - {name: c, token_sha256: " + h1 + "}\n", "callers are bound to the space \"default\""},
		{"caller clashes with a user", sp + "callers:\n  - {name: alice, token_sha256: " + h1 + "}\n" + users(key("k", h2, "a")), "duplicate caller or user"},
		{"caller hash clashes with a key", sp + "callers:\n  - {name: c, token_sha256: " + h1 + "}\n" + users(key("k", h1, "a")), "same sha256"},
		{"bad space zones", "spaces:\n  - name: a\n    zones: [{name: x, prefix: \"x/\", write: nonsense}]\n" + users(key("k", h1, "a")), "zones"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := baseCfg().Parse([]byte(tc.yaml))
			switch {
			case tc.err == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Fatalf("err = %v, want it to contain %q", err, tc.err)
			}
		})
	}
}

func TestSpaceDefaultsAndCompat(t *testing.T) {
	h := strings.Repeat("c", 64)
	// No spaces: one space "default" at OBS_VAULT_DIR; callers keep working.
	c, err := baseCfg().Parse([]byte("callers:\n  - {name: old, token_sha256: " + h + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	specs := c.SpaceSpecs()
	if len(specs) != 1 || specs[0].Name != "default" || specs[0].Dir != "/vault" || len(specs[0].Zones) == 0 {
		t.Errorf("specs = %+v", specs)
	}
	ks := c.KeySpecs()
	if len(ks) != 1 || ks[0].User != "old" || ks[0].Key != "old" || ks[0].SHA256 != h || len(ks[0].Spaces) != 1 || ks[0].Spaces[0] != "default" {
		t.Errorf("keys = %+v", ks)
	}

	// With spaces: dir defaults to <vault>/<name>, zones to the top level; a
	// caller is bound to the space "default" only; user keys are sorted and carry expiry.
	y := "zones:\n  - {name: root, prefix: \"\", git: true, write: allow, search_default: true}\n" +
		"spaces:\n  - {name: b, description: B}\n  - {name: a, dir: /elsewhere}\n  - {name: default}\n" +
		"callers:\n  - {name: old, token_sha256: " + h + "}\n" +
		"users:\n  - name: u\n    disabled: true\n    keys:\n      - {name: k, sha256: " + strings.Repeat("D", 64) + ", spaces: [b, a], expires: 2027-06-30}\n"
	c, err = baseCfg().Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	specs = c.SpaceSpecs()
	if len(specs) != 3 || specs[0].Name != "a" || specs[0].Dir != "/elsewhere" || specs[1].Dir != "/vault/b" || specs[1].Description != "B" ||
		len(specs[1].Zones) != 1 || specs[1].Zones[0].Name != "root" {
		t.Errorf("specs = %+v", specs)
	}
	ks = c.KeySpecs()
	if len(ks) != 2 || strings.Join(ks[0].Spaces, ",") != "default" {
		t.Fatalf("caller keys = %+v", ks)
	}
	u := ks[1]
	if u.User != "u" || strings.Join(u.Spaces, ",") != "a,b" || !u.Disabled || u.SHA256 != strings.Repeat("d", 64) ||
		u.Expires == nil || u.Expires.Format("2006-01-02T15:04:05Z") != "2027-06-30T00:00:00Z" {
		t.Errorf("user key = %+v", u)
	}
}

func TestEditPreservesOtherKeys(t *testing.T) {
	h := strings.Repeat("e", 64)
	path := write(t, "# keep this comment\ntimezone: Asia/Tokyo\nmax_read_bytes: 1000\ncallers:\n  - {name: old, token_sha256: "+h+"}\n")
	base := &Config{VaultDir: "/vault", ConfigFile: path, ScanInterval: DefaultScanInterval, ExternalQuiet: DefaultExternalQuiet}
	next, err := base.Edit(func(d *Doc) error {
		d.Spaces = []Space{{Name: "notes", Description: "N"}}
		d.Users = []User{{Name: "u", Keys: []Key{{Name: "k", SHA256: strings.Repeat("f", 64), Spaces: []string{"notes"}}}}}
		d.Callers = nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Users) != 1 || next.Timezone != "Asia/Tokyo" || next.MaxReadBytes != 1000 {
		t.Errorf("next = %+v", next)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"# keep this comment", "timezone: Asia/Tokyo", "notes", "sha256: " + strings.Repeat("f", 64)} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("file lost %q:\n%s", want, raw)
		}
	}
	if strings.Contains(string(raw), "callers") {
		t.Errorf("callers should be gone:\n%s", raw)
	}
	again, err := base.Parse(raw)
	if err != nil || again.ConfigHash != Hash(raw) {
		t.Errorf("rewritten file does not load: %v", err)
	}
	// A failing edit leaves the file alone.
	before := raw
	if _, err := base.Edit(func(d *Doc) error { d.Users[0].Keys[0].Spaces = []string{"ghost"}; return nil }); err == nil {
		t.Error("invalid edit accepted")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("file changed by a rejected edit")
	}
}
