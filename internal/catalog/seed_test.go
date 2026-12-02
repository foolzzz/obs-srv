package catalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
)

func writeSeed(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func importSeed(t *testing.T, c *Catalog, body string, history []AuditEntry) (SeedResult, error) {
	t.Helper()
	s, err := ReadSeed(writeSeed(t, body))
	if err != nil {
		return SeedResult{}, err
	}
	return c.Import(context.Background(), s, history)
}

// The configuration shipped by earlier versions: callers only, no vaults, no
// zones. It becomes vault "default" in <data>/vaults/default with the old
// built-in spaces, and each caller a user with one key bound to it.
func TestSeedLegacyCallers(t *testing.T) {
	c, _ := newCatalog(t)
	res, err := importSeed(t, c, `
callers:
  - name: agent
    token_sha256: "`+strings.ToUpper(hashOf("agent"))+`"
  - name: looper
    token_sha256: "`+hashOf("looper")+`"
allowed_hosts: [notes.example.com]
timezone: Asia/Shanghai
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Vaults != 1 || res.Spaces != 4 || res.Users != 2 || res.Keys != 2 {
		t.Fatalf("result = %+v", res)
	}
	s := must[*Snapshot](t)(c.Load(context.Background()))
	v, ok := s.Vault("default")
	if !ok || v.Dir != filepath.Join(c.DataDir(), VaultsDir, "default") {
		t.Fatalf("vault default = %+v", v)
	}
	if !reflect.DeepEqual(v.Spaces, sortSpaces(LegacyDefaultSpaces())) {
		t.Errorf("spaces:\n%+v\nwant\n%+v", v.Spaces, sortSpaces(LegacyDefaultSpaces()))
	}
	k, ok := s.Key("agent", "agent")
	if !ok || k.SHA256 != hashOf("agent") || !reflect.DeepEqual(k.Vaults, []string{"default"}) {
		t.Errorf("agent key = %+v", k)
	}
	sum, path, err := c.SeedSHA256(context.Background())
	if err != nil || sum != res.SHA256 || path != res.Path {
		t.Errorf("seed meta = %s %s %v", sum, path, err)
	}
	entries := must[[]AuditEntry](t)(c.ListAudit(context.Background(), 10, 0))
	if len(entries) != 1 || entries[0].Op != "seed" || entries[0].Actor != SeedActor || !strings.Contains(entries[0].Detail, `"keys":2`) {
		t.Errorf("audit = %+v", entries)
	}
}

func sortSpaces(in []Space) []Space {
	out := append([]Space(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j].Name < out[i].Name {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestSeedFullSchema(t *testing.T) {
	c, clk := newCatalog(t)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	exp := clk.Now().Add(30 * 24 * time.Hour).Format("2006-01-02")
	res, err := importSeed(t, c, `
spaces:
  - name: notes
    prefix: notes
    git: true
    write: allow
    search_default: true
vaults:
  - name: default
    description: general
  - name: recipes
    description: cooking
    dir: `+outside+`
    spaces:
      - name: drafts
        prefix: drafts/
        write: flag
        flag: allow_drafts
      - name: gen
        prefix: gen/
        write: registered
        registered: [gen/report]
users:
  - name: alice
    keys:
      - name: laptop
        sha256: "`+hashOf("laptop")+`"
        vaults: [default, recipes]
        expires: 2020-01-01
  - name: bot
    disabled: true
    keys:
      - name: main
        sha256: "`+hashOf("main")+`"
        vaults: [recipes]
admins:
  - name: me
    sha256: "`+hashOf("admin-me")+`"
    expires: `+exp+`
admin_accounts:
  - name: ops
    password_bcrypt: "`+testBcrypt+`"
    must_change_password: true
max_read_bytes: 1000
external_author: ext
allowed_origins: [https://a.example]
`, []AuditEntry{
		{Time: clk.Now().Add(-48 * time.Hour), Actor: "me", Op: "user.add", Target: "alice", Source: "127.0.0.1", Detail: `{"commit":"abc"}`},
		{Time: clk.Now().Add(-24 * time.Hour), Actor: "local", Op: "admin-key.gen", Target: "me", Source: "local"},
		{Actor: "broken"}, // skipped: no time, no op
	})
	if err != nil {
		t.Fatal(err)
	}
	want := SeedResult{Path: res.Path, SHA256: res.SHA256, Vaults: 2, Spaces: 3, Users: 2, Keys: 2, AdminKeys: 1, AdminAccounts: 1, History: 2}
	if res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	s := must[*Snapshot](t)(c.Load(context.Background()))
	def, _ := s.Vault("default")
	rec, _ := s.Vault("recipes")
	if def.Dir != filepath.Join(c.DataDir(), VaultsDir, "default") || def.Description != "general" || len(def.Spaces) != 1 || def.Spaces[0].Prefix != "notes/" {
		t.Errorf("default = %+v", def)
	}
	if rec.Dir != outside || len(rec.Spaces) != 2 || rec.Spaces[0].Name != "drafts" || rec.Spaces[0].Flag != "allow_drafts" ||
		!reflect.DeepEqual(rec.Spaces[1].Registered, []string{"gen/report/"}) {
		t.Errorf("recipes = %+v", rec)
	}
	if k, _ := s.Key("alice", "laptop"); k.ExpiresAt == nil || k.ExpiresAt.Year() != 2020 || len(k.Vaults) != 2 {
		t.Errorf("alice/laptop = %+v", k)
	}
	if u, _ := s.User("bot"); !u.Disabled {
		t.Error("bot not disabled")
	}
	if len(s.AdminKeys) != 1 || s.AdminKeys[0].ExpiresAt.Format("2006-01-02") != exp {
		t.Errorf("admin keys = %+v", s.AdminKeys)
	}
	if a, ok := s.AdminAccount("ops"); !ok || !a.MustChangePassword || a.PasswordBcrypt != testBcrypt {
		t.Errorf("admin account = %+v", a)
	}
	entries := must[[]AuditEntry](t)(c.ListAudit(context.Background(), 10, 0))
	if len(entries) != 3 || entries[0].Op != "seed" || entries[1].Op != "admin-key.gen" || entries[2].Op != "user.add" || entries[2].Detail != `{"commit":"abc"}` {
		t.Errorf("audit = %+v", entries)
	}
	sd, err := ReadSeed(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, st := range sd.Settings() {
		keys = append(keys, st.Key+"="+st.Env)
	}
	wantKeys := []string{"allowed_origins=OBS_ALLOWED_ORIGINS", "external_author=OBS_EXTERNAL_AUTHOR", "max_read_bytes=OBS_MAX_READ_BYTES"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("settings = %v, want %v", keys, wantKeys)
	}
}

// With an applier, a change runs its function twice (a dry run, then the
// commit); the seed result and its audit detail count each object once.
func TestSeedCountsWithAnApplier(t *testing.T) {
	c, _ := newCatalog(t)
	withApplier(t, c)
	res, err := importSeed(t, c, "callers:\n  - name: a\n    token_sha256: \""+hashOf("a")+"\"\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Vaults != 1 || res.Spaces != 4 || res.Users != 1 || res.Keys != 1 {
		t.Fatalf("result = %+v", res)
	}
	entries := must[[]AuditEntry](t)(c.ListAudit(context.Background(), 10, 0))
	if len(entries) != 1 || !strings.Contains(entries[0].Detail, `"vaults":1,`) || !strings.Contains(entries[0].Detail, `"keys":1,`) {
		t.Fatalf("audit = %+v", entries)
	}
}

// An explicit empty spaces list means no spaces; leaving the key out means
// the four built-in ones of earlier versions.
func TestSeedExplicitlyNoSpaces(t *testing.T) {
	c, _ := newCatalog(t)
	res, err := importSeed(t, c, "spaces: []\nvaults:\n  - name: plain\n  - name: own\n    spaces:\n      - {name: n, prefix: n/}\n  - name: none\n    spaces: []\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	s := must[*Snapshot](t)(c.Load(context.Background()))
	plain, _ := s.Vault("plain")
	own, _ := s.Vault("own")
	none, _ := s.Vault("none")
	if res.Spaces != 1 || len(plain.Spaces) != 0 || len(own.Spaces) != 1 || len(none.Spaces) != 0 {
		t.Fatalf("spaces: plain %v own %v none %v (%+v)", plain.Spaces, own.Spaces, none.Spaces, res)
	}
}

// A bad seed imports nothing at all.
func TestSeedRefused(t *testing.T) {
	future := time.Now().Add(24 * time.Hour).Format("2006-01-02")
	tests := []struct {
		name, body, want string
	}{
		{"unknown key", "callers: []\nzonez: []\n", "zonez"},
		{"old name zones", "zones:\n  - name: z\n    prefix: z/\n", "`zones:` is now `spaces:`"},
		{"old vault list", "spaces:\n  - name: default\n", "has no prefix"},
		{"old vault zones", "vaults:\n  - name: default\n    zones: []\n", "`zones:` is now `spaces:`"},
		{"old key binding", "vaults:\n  - name: default\nusers:\n  - name: u\n    keys:\n      - name: k\n        sha256: \"" + hashOf("k") + "\"\n        spaces: [default]\n", "listed under `vaults:`"},
		{"callers without default", "vaults:\n  - name: other\ncallers:\n  - name: a\n    token_sha256: \"" + hashOf("a") + "\"\n", `vault "default"`},
		{"duplicate hash", "callers:\n  - name: a\n    token_sha256: \"" + hashOf("a") + "\"\n  - name: b\n    token_sha256: \"" + hashOf("a") + "\"\n", "same sha256"},
		{"duplicate user", "callers:\n  - name: a\n    token_sha256: \"" + hashOf("a") + "\"\nusers:\n  - name: a\n", "already exists"},
		{"key to unknown vault", "vaults:\n  - name: default\nusers:\n  - name: u\n    keys:\n      - name: k\n        sha256: \"" + hashOf("k") + "\"\n        vaults: [nope]\n", `no vault "nope"`},
		{"key to no vault", "vaults:\n  - name: default\nusers:\n  - name: u\n    keys:\n      - name: k\n        sha256: \"" + hashOf("k") + "\"\n", "at least one vault"},
		{"bad expires", "vaults:\n  - name: default\nusers:\n  - name: u\n    keys:\n      - name: k\n        sha256: \"" + hashOf("k") + "\"\n        vaults: [default]\n        expires: soon\n", "invalid expires"},
		{"admin without expiry", "admins:\n  - name: me\n    sha256: \"" + hashOf("me") + "\"\n", "needs an expires"},
		{"admin too long", "admins:\n  - name: me\n    sha256: \"" + hashOf("me") + "\"\n    expires: 2099-01-01\n", "365 days"},
		{"duplicate admin", "admins:\n  - name: me\n    sha256: \"" + hashOf("me") + "\"\n    expires: " + future + "\n  - name: me\n    sha256: \"" + hashOf("me2") + "\"\n    expires: " + future + "\n", "duplicate admin key"},
		{"admin hash of a key", "callers:\n  - name: a\n    token_sha256: \"" + hashOf("a") + "\"\nadmins:\n  - name: me\n    sha256: \"" + hashOf("a") + "\"\n    expires: " + future + "\n", "same sha256"},
		{"bad bcrypt", "admin_accounts:\n  - name: ops\n    password_bcrypt: nope\n", "bcrypt"},
		{"bad space policy", "spaces:\n  - name: z\n    prefix: z/\n    write: sometimes\ncallers: []\n", "unknown write policy"},
		{"bad space prefix", "spaces:\n  - name: z\n    prefix: ../z/\ncallers: []\n", "'..'"},
		{"duplicate space", "spaces:\n  - name: z\n    prefix: z/\n  - name: z\n    prefix: y/\n", "already has a space"},
		{"nested vaults", "vaults:\n  - name: a\n    dir: /tmp/obs-seed-x\n  - name: b\n    dir: /tmp/obs-seed-x/b\n", "equal or nested"},
		{"bad vault name", "vaults:\n  - name: Bad\n", "invalid vault name"},
		{"not yaml", "callers: [", "seed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newCatalog(t)
			_, err := importSeed(t, c, tt.body, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			s := must[*Snapshot](t)(c.Load(context.Background()))
			if !s.Empty() || auditCount(t, c) != 0 {
				t.Fatal("a refused seed left data behind")
			}
		})
	}
}

func TestSeedVaultMayNotHoldTheSeed(t *testing.T) {
	c, _ := newCatalog(t)
	vaultDir := filepath.Join(t.TempDir(), "v")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(vaultDir, "config.yaml")
	if err := os.WriteFile(p, []byte("vaults:\n  - name: v\n    dir: "+vaultDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSeed(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Import(context.Background(), s, nil); err == nil || !strings.Contains(err.Error(), "lies inside vault") {
		t.Fatalf("err = %v", err)
	}
}

func TestSeedOnlyIntoEmptyCatalog(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	must[User](t)(c.AddUser(ctx, admin, "someone"))
	before := state(t, c)
	if _, err := importSeed(t, c, "vaults:\n  - name: x\n", nil); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("err = %v, want ErrNotEmpty", err)
	}
	if state(t, c) != before {
		t.Fatal("a skipped seed changed the catalog")
	}
}

func TestCheckSeedTouchesNothing(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	p := writeSeed(t, "callers:\n  - name: a\n    token_sha256: \""+hashOf("a")+"\"\ntimezone: UTC\n")
	res, s, err := CheckSeed(context.Background(), p, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Vaults != 1 || res.Keys != 1 || len(s.Settings()) != 1 {
		t.Fatalf("res = %+v settings %v", res, s.Settings())
	}
	if _, err := os.Stat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check created the data directory: %v", err)
	}
	// A seed vault at the data directory itself is refused.
	p = writeSeed(t, "vaults:\n  - name: v\n    dir: "+dataDir+"\n")
	if _, _, err := CheckSeed(context.Background(), p, dataDir); err == nil || !strings.Contains(err.Error(), "holds the catalog") {
		t.Fatalf("err = %v", err)
	}
}

// seed check also makes sure each vault directory can be created.
func TestCheckSeedVaultDirectories(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	blocked := t.TempDir()
	if err := os.Chmod(blocked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(blocked, 0o700) })
	p := writeSeed(t, "vaults:\n  - {name: notes, dir: "+filepath.Join(blocked, "notes")+"}\n")
	if _, _, err := CheckSeed(context.Background(), p, filepath.Join(t.TempDir(), "data")); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(blocked, "notes")); !os.IsNotExist(err) {
		t.Error("seed check created a directory")
	}
}

func TestFindSeed(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml")
	if err := os.WriteFile(b, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := FindSeed([]string{a, b}); err != nil || got != b {
		t.Fatalf("got %q %v", got, err)
	}
	if got, err := FindSeed([]string{a}); err != nil || got != "" {
		t.Fatalf("none: %q %v", got, err)
	}
	if _, err := FindSeed([]string{dir}); err == nil {
		t.Fatal("a directory as seed")
	}
}

// The audit trail an earlier version kept in the config directory's git
// repository comes along with the seed.
func TestConfigHistory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if got, err := ConfigHistory(ctx, cfg); err != nil || got != nil {
		t.Fatalf("no repository: %v %v", got, err)
	}
	g := gitx.New(dir)
	if _, err := g.Run(ctx, "init", "-q"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	body := "callers:\n  - name: a\n    token_sha256: \"" + hashOf("a") + "\"\n"
	for i, c := range []struct{ author, msg string }{
		{"local", "snapshot config.yaml\n\nsource: local"},
		{"me", "user.add alice\n\nsource: 127.0.0.1"},
	} {
		if err := os.WriteFile(cfg, []byte(body+strings.Repeat("#\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := g.Commit(ctx, []string{"config.yaml"}, c.author, c.msg); err != nil {
			t.Fatal(err)
		}
	}
	hist, err := ConfigHistory(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 2 || hist[0].Op != "snapshot" || hist[1].Op != "user.add" || hist[1].Target != "alice" ||
		hist[1].Actor != "me" || hist[1].Source != "127.0.0.1" || !strings.Contains(hist[1].Detail, `"commit"`) {
		t.Fatalf("history = %+v", hist)
	}
	c, _ := newCatalog(t)
	s, err := ReadSeed(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Import(ctx, s, hist)
	if err != nil || res.History != 2 {
		t.Fatalf("import: %+v %v", res, err)
	}
	entries := must[[]AuditEntry](t)(c.ListAudit(ctx, 10, 0))
	if len(entries) != 3 || entries[1].Op != "user.add" || entries[2].Op != "snapshot" {
		t.Fatalf("audit = %+v", entries)
	}
}
