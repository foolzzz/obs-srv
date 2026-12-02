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
	if !c.ReadOnly || c.ScanInterval.Seconds() != 5 || c.DataDir != DefaultDataDir || len(c.Spaces) == 0 ||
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

func TestDataDirEnv(t *testing.T) {
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - name: a\n    token_sha256: "+hash+"\n"))
	for _, tc := range []struct{ data, old, want string }{
		{"", "", DefaultDataDir},
		{"", "/old", "/old"}, // the former name still works
		{"/new", "/old", "/new"},
	} {
		t.Setenv("OBS_DATA_DIR", tc.data)
		t.Setenv("OBS_VAULT_DIR", tc.old)
		c, err := Load()
		if err != nil || c.DataDir != tc.want {
			t.Errorf("OBS_DATA_DIR=%q OBS_VAULT_DIR=%q: DataDir %q, %v; want %q", tc.data, tc.old, c.DataDir, err, tc.want)
		}
	}
}

// A config that uses the names from before vaults and spaces were renamed
// must be refused, not read with a different meaning.
func TestRenamedKeysAreRefused(t *testing.T) {
	callers := "callers:\n  - {name: c, token_sha256: " + hash + "}\n"
	cases := []struct{ name, body, want string }{
		{"old vault list", "spaces:\n  - {name: default, description: General}\n" + callers, "The vault list is now `vaults:`"},
		{"old vault list with dir", "spaces:\n  - {name: default, dir: /v/default}\n" + callers, "need a prefix"},
		{"old top-level zones", "vaults:\n  - {name: default}\nzones:\n  - {name: x, prefix: x/}\n" + callers, "`zones:` is now `spaces:`"},
		{"old per-vault zones", "vaults:\n  - name: default\n    zones: [{name: x, prefix: x/}]\n" + callers, "vault \"default\": `zones:` is now `spaces:`"},
		{"per-vault space without prefix", "vaults:\n  - name: default\n    spaces: [{name: x}]\n" + callers, "need a prefix"},
		{"old key binding", "vaults:\n  - {name: a}\nusers:\n  - name: u\n    keys:\n      - {name: k, sha256: " + hash + ", spaces: [a]}\n", "key u/k: the vaults a key is bound to are now listed under `vaults:`"},
		{"spaces with prefixes", "spaces:\n  - {name: x, prefix: x/}\n  - {name: root, prefix: \"\", git: false}\n" + callers, ""},
		{"per-vault spaces with prefixes", "vaults:\n  - name: default\n    spaces: [{name: x, prefix: x/}]\n" + callers, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := baseCfg().Parse([]byte(tc.body))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v; want it to contain %q", err, tc.want)
			}
		})
	}
}

func baseCfg() *Config {
	return &Config{DataDir: "/vault", ScanInterval: DefaultScanInterval, ExternalQuiet: DefaultExternalQuiet}
}

func TestParseValidation(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("b", 64)
	key := func(name, h, vaults string) string {
		return "{name: " + name + ", sha256: " + h + ", vaults: [" + vaults + "]}"
	}
	users := func(keys ...string) string {
		return "users:\n  - name: alice\n    keys:\n      - " + strings.Join(keys, "\n      - ") + "\n"
	}
	sp := "vaults:\n  - {name: a}\n  - {name: b}\n  - {name: default}\n"
	tests := []struct {
		name string
		yaml string
		err  string // substring; empty = valid
	}{
		{"valid", sp + users(key("k", h1, "a, b")), ""},
		{"valid with expiry", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", vaults: [a], expires: 2027-06-30}\n", ""},
		{"valid rfc3339 expiry", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", vaults: [a], expires: \"2027-06-30T10:00:00+02:00\"}\n", ""},
		{"vault name uppercase", "vaults:\n  - {name: Bad}\n" + users(key("k", h1, "Bad")), "invalid vault name"},
		{"vault name leading dash", "vaults:\n  - {name: -x}\n" + users(key("k", h1, "-x")), "invalid vault name"},
		{"vault name too long", "vaults:\n  - {name: " + strings.Repeat("a", 33) + "}\n" + users(key("k", h1, "a")), "invalid vault name"},
		{"duplicate vault", "vaults:\n  - {name: a}\n  - {name: a, dir: /other}\n" + users(key("k", h1, "a")), "duplicate vault"},
		{"user name with a slash", "vaults:\n  - {name: a}\nusers:\n  - name: a/b\n    keys:\n      - " + key("k", h1, "a") + "\n", "invalid user name"},
		{"duplicate user", sp + "users:\n  - {name: u, keys: [" + key("k", h1, "a") + "]}\n  - {name: u, keys: [" + key("k", h2, "a") + "]}\n", "duplicate"},
		{"invalid key name", sp + users(key("bad name", h1, "a")), "invalid key name"},
		{"duplicate key in one user", sp + users(key("k", h1, "a"), key("k", h2, "a")), "duplicate key"},
		{"same key name under two users", sp + "users:\n  - {name: u, keys: [" + key("k", h1, "a") + "]}\n  - {name: v, keys: [" + key("k", h2, "a") + "]}\n", ""},
		{"key bound to an unknown vault", sp + users(key("k", h1, "zzz")), "unknown vault"},
		{"key bound to no vault", sp + users(key("k", h1, "")), "no vault"},
		{"short hash", sp + users(key("k", "abc", "a")), "64-hex"},
		{"non-hex hash", sp + users(key("k", strings.Repeat("g", 64), "a")), "64-hex"},
		{"duplicate hash", sp + users(key("k1", h1, "a"), key("k2", h1, "a")), "same sha256"},
		{"duplicate hash differing in case", sp + users(key("k1", h1, "a"), key("k2", strings.ToUpper(h1), "a")), "same sha256"},
		{"bad expires", sp + "users:\n  - name: u\n    keys:\n      - {name: k, sha256: " + h1 + ", vaults: [a], expires: tomorrow}\n", "invalid expires"},
		{"nested dirs", "vaults:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/x/y}\n" + users(key("k", h1, "a")), "nested"},
		{"equal dirs", "vaults:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/x/}\n" + users(key("k", h1, "a")), "nested"},
		{"sibling dirs are fine", "vaults:\n  - {name: a, dir: /v/x}\n  - {name: b, dir: /v/xy}\n" + users(key("k", h1, "a")), ""},
		{"no keys at all", sp, "at least one"},
		{"legacy callers only", "callers:\n  - {name: c, token_sha256: " + h1 + "}\n", ""},
		{"callers and users coexist", sp + "callers:\n  - {name: c, token_sha256: " + h1 + "}\n" + users(key("k", h2, "a")), ""},
		{"callers without a default vault", "vaults:\n  - {name: a}\ncallers:\n  - {name: c, token_sha256: " + h1 + "}\n", "callers are bound to the vault \"default\""},
		{"caller clashes with a user", sp + "callers:\n  - {name: alice, token_sha256: " + h1 + "}\n" + users(key("k", h2, "a")), "duplicate caller or user"},
		{"caller hash clashes with a key", sp + "callers:\n  - {name: c, token_sha256: " + h1 + "}\n" + users(key("k", h1, "a")), "same sha256"},
		{"bad vault spaces", "vaults:\n  - name: a\n    spaces: [{name: x, prefix: \"x/\", write: nonsense}]\n" + users(key("k", h1, "a")), "spaces"},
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

func TestVaultDefaultsAndCompat(t *testing.T) {
	h := strings.Repeat("c", 64)
	// No vaults: one vault "default" at OBS_DATA_DIR; callers keep working.
	c, err := baseCfg().Parse([]byte("callers:\n  - {name: old, token_sha256: " + h + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	specs := c.VaultSpecs()
	if len(specs) != 1 || specs[0].Name != "default" || specs[0].Dir != "/vault" || len(specs[0].Spaces) == 0 {
		t.Errorf("specs = %+v", specs)
	}
	ks := c.KeySpecs()
	if len(ks) != 1 || ks[0].User != "old" || ks[0].Key != "old" || ks[0].SHA256 != h || len(ks[0].Vaults) != 1 || ks[0].Vaults[0] != "default" {
		t.Errorf("keys = %+v", ks)
	}

	// With vaults: dir defaults to <data dir>/<name>, spaces to the top level; a
	// caller is bound to the vault "default" only; user keys are sorted and carry expiry.
	y := "spaces:\n  - {name: root, prefix: \"\", git: true, write: allow, search_default: true}\n" +
		"vaults:\n  - {name: b, description: B}\n  - {name: a, dir: /elsewhere}\n  - {name: default}\n" +
		"callers:\n  - {name: old, token_sha256: " + h + "}\n" +
		"users:\n  - name: u\n    disabled: true\n    keys:\n      - {name: k, sha256: " + strings.Repeat("D", 64) + ", vaults: [b, a], expires: 2027-06-30}\n"
	c, err = baseCfg().Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	specs = c.VaultSpecs()
	if len(specs) != 3 || specs[0].Name != "a" || specs[0].Dir != "/elsewhere" || specs[1].Dir != "/vault/b" || specs[1].Description != "B" ||
		len(specs[1].Spaces) != 1 || specs[1].Spaces[0].Name != "root" {
		t.Errorf("specs = %+v", specs)
	}
	ks = c.KeySpecs()
	if len(ks) != 2 || strings.Join(ks[0].Vaults, ",") != "default" {
		t.Fatalf("caller keys = %+v", ks)
	}
	u := ks[1]
	if u.User != "u" || strings.Join(u.Vaults, ",") != "a,b" || !u.Disabled || u.SHA256 != strings.Repeat("d", 64) ||
		u.Expires == nil || u.Expires.Format("2006-01-02T15:04:05Z") != "2027-06-30T00:00:00Z" {
		t.Errorf("user key = %+v", u)
	}
}

func TestEditPreservesOtherKeys(t *testing.T) {
	h := strings.Repeat("e", 64)
	path := write(t, "# keep this comment\ntimezone: Asia/Tokyo\nmax_read_bytes: 1000\ncallers:\n  - {name: old, token_sha256: "+h+"}\n")
	base := &Config{DataDir: "/vault", ConfigFile: path, ScanInterval: DefaultScanInterval, ExternalQuiet: DefaultExternalQuiet}
	next, err := base.Edit(func(d *Doc) error {
		d.Vaults = []Vault{{Name: "notes", Description: "N"}}
		d.Users = []User{{Name: "u", Keys: []Key{{Name: "k", SHA256: strings.Repeat("f", 64), Vaults: []string{"notes"}}}}}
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
	if _, err := base.Edit(func(d *Doc) error { d.Users[0].Keys[0].Vaults = []string{"ghost"}; return nil }); err == nil {
		t.Error("invalid edit accepted")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("file changed by a rejected edit")
	}
}
