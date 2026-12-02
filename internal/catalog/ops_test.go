package catalog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

// Every refused operation names its rule with a Kind and leaves the catalog,
// the audit log included, exactly as it was.
func TestRefusedOperationsChangeNothing(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("x", maxDescription+1)
	tests := []struct {
		name string
		op   func(c *Catalog) error
		want Kind
		msg  string // part of the message
	}{
		// vaults
		{"vault bad name", func(c *Catalog) error { _, err := c.AddVault(ctx, admin, VaultInput{Name: "A"}); return err }, Invalid, "invalid vault name"},
		{"vault dup", func(c *Catalog) error { _, err := c.AddVault(ctx, admin, VaultInput{Name: "a"}); return err }, Conflict, "already exists"},
		{"vault at data dir", func(c *Catalog) error {
			_, err := c.AddVault(ctx, admin, VaultInput{Name: "c", Dir: c.DataDir()})
			return err
		}, Invalid, "holds the catalog"},
		{"vault containing data dir", func(c *Catalog) error {
			_, err := c.AddVault(ctx, admin, VaultInput{Name: "c", Dir: filepath.Dir(c.DataDir())})
			return err
		}, Invalid, "holds the catalog"},
		{"vault inside another", func(c *Catalog) error {
			_, err := c.AddVault(ctx, admin, VaultInput{Name: "c", Dir: filepath.Join(c.DataDir(), VaultsDir, "a", "sub")})
			return err
		}, Invalid, "equal or nested"},
		{"vault around another", func(c *Catalog) error {
			_, err := c.AddVault(ctx, admin, VaultInput{Name: "c", Dir: filepath.Join(c.DataDir(), VaultsDir)})
			return err
		}, Invalid, "equal or nested"},
		{"vault long description", func(c *Catalog) error {
			_, err := c.AddVault(ctx, admin, VaultInput{Name: "c", Description: long})
			return err
		}, Invalid, "longer than"},
		{"vault update missing", func(c *Catalog) error { _, err := c.UpdateVault(ctx, admin, "zz", "d"); return err }, NotFound, `no vault "zz"`},
		{"vault remove bound", func(c *Catalog) error { _, err := c.RemoveVault(ctx, admin, "b", false); return err }, Conflict, "alice/k2"},
		{"vault remove strands key", func(c *Catalog) error { _, err := c.RemoveVault(ctx, admin, "a", true); return err }, Invalid, "alice/k1"},
		{"vault remove missing", func(c *Catalog) error { _, err := c.RemoveVault(ctx, admin, "zz", true); return err }, NotFound, ""},
		// spaces
		{"space parent prefix", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "../x/"})
			return err
		}, Invalid, "'..'"},
		{"space absolute prefix", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "/x/"})
			return err
		}, Invalid, "relative"},
		{"space hidden prefix", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: ".obsidian/"})
			return err
		}, Invalid, "hidden"},
		{"space empty segment", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "a//b"})
			return err
		}, Invalid, "empty path segment"},
		{"space backslash", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: `a\b`})
			return err
		}, Invalid, "separator"},
		{"space bad name", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s s", Prefix: "x/"})
			return err
		}, Invalid, "invalid space name"},
		{"space bad policy", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "x/", Write: "maybe"})
			return err
		}, Invalid, "unknown write policy"},
		{"space flag without name", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "x/", Write: WriteFlag})
			return err
		}, Invalid, "needs a flag name"},
		{"space flag on allow", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "x/", Flag: "f"})
			return err
		}, Invalid, "only used with write policy flag"},
		{"space registered outside", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "gen/", Write: WriteRegistered, Registered: []string{"other/x/"}})
			return err
		}, Invalid, "not under the prefix"},
		{"space registered on allow", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "gen/", Registered: []string{"gen/x/"}})
			return err
		}, Invalid, "only used with write policy registered"},
		{"space root name", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "root", Prefix: "x/"})
			return err
		}, Invalid, "reserved"},
		{"space negative stale", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "x/", StaleDays: -1})
			return err
		}, Invalid, "negative"},
		{"space dup name", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "y/"})
			return err
		}, Conflict, "already has a space"},
		{"space dup prefix any case", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "NOTES"})
			return err
		}, Conflict, "already has the prefix"},
		{"space second fallback", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "a", Space{Name: "all", Prefix: ""})
			return err
		}, Conflict, "fallback"},
		{"space unknown vault", func(c *Catalog) error {
			_, err := c.AddSpace(ctx, admin, "zz", Space{Name: "s", Prefix: "x/"})
			return err
		}, NotFound, ""},
		{"space update missing", func(c *Catalog) error {
			_, err := c.UpdateSpace(ctx, admin, "a", "zz", SpacePatch{Git: ptr(true)})
			return err
		}, NotFound, ""},
		{"space update to dup prefix", func(c *Catalog) error {
			_, err := c.UpdateSpace(ctx, admin, "a", "notes", SpacePatch{Prefix: ptr("")})
			return err
		}, Conflict, "fallback"},
		{"space update flag policy without flag", func(c *Catalog) error {
			_, err := c.UpdateSpace(ctx, admin, "a", "notes", SpacePatch{Write: ptr(WriteFlag)})
			return err
		}, Invalid, "needs a flag name"},
		{"space remove missing", func(c *Catalog) error { _, err := c.RemoveSpace(ctx, admin, "b", "notes"); return err }, NotFound, ""},
		// users
		{"user bad name", func(c *Catalog) error { _, err := c.AddUser(ctx, admin, "a b"); return err }, Invalid, "invalid user name"},
		{"user dup", func(c *Catalog) error { _, err := c.AddUser(ctx, admin, "alice"); return err }, Conflict, ""},
		{"user disable missing", func(c *Catalog) error { _, err := c.SetUserDisabled(ctx, admin, "zz", true); return err }, NotFound, ""},
		// keys
		{"key bad hash", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: "abc", Vaults: []string{"a"}})
			return err
		}, Invalid, "64-hex"},
		{"key no vault", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: hashOf("x")})
			return err
		}, Invalid, "at least one vault"},
		{"key unknown vault", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: hashOf("x"), Vaults: []string{"zz"}})
			return err
		}, NotFound, `no vault "zz"`},
		{"key vault twice", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: hashOf("x"), Vaults: []string{"a", "a"}})
			return err
		}, Invalid, "twice"},
		{"key unknown user", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "zz", Name: "k", SHA256: hashOf("x"), Vaults: []string{"a"}})
			return err
		}, NotFound, "no user"},
		{"key dup name", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "alice", Name: "k1", SHA256: hashOf("x"), Vaults: []string{"a"}})
			return err
		}, Conflict, "already has a key"},
		{"key dup hash any case", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: strings.ToUpper(hashOf("k1")), Vaults: []string{"a"}})
			return err
		}, Conflict, "same sha256"},
		{"key hash of admin key", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: hashOf("root"), Vaults: []string{"a"}})
			return err
		}, Conflict, "same sha256"},
		{"key expired", func(c *Catalog) error {
			_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "k", SHA256: hashOf("x"), Vaults: []string{"a"}, ExpiresAt: ptr(c.now().Add(-time.Second))})
			return err
		}, Invalid, "in the past"},
		{"bind twice", func(c *Catalog) error { _, err := c.BindKey(ctx, admin, "alice", "k2", "b"); return err }, Conflict, "already bound"},
		{"bind unknown vault", func(c *Catalog) error { _, err := c.BindKey(ctx, admin, "alice", "k1", "zz"); return err }, NotFound, ""},
		{"unbind last", func(c *Catalog) error { _, err := c.UnbindKey(ctx, admin, "alice", "k1", "a"); return err }, Invalid, "at least one vault"},
		{"unbind not bound", func(c *Catalog) error { _, err := c.UnbindKey(ctx, admin, "alice", "k1", "b"); return err }, NotFound, "not bound"},
		{"revoke missing", func(c *Catalog) error { _, err := c.RevokeKey(ctx, admin, "alice", "zz"); return err }, NotFound, ""},
		// admin keys
		{"admin key no expiry", func(c *Catalog) error { _, err := c.PutAdminKey(ctx, Local, "x", hashOf("x"), time.Time{}); return err }, Invalid, "needs an expiry"},
		{"admin key too long", func(c *Catalog) error {
			_, err := c.PutAdminKey(ctx, Local, "x", hashOf("x"), c.now().Add(MaxAdminKeyLifetime+time.Hour))
			return err
		}, Invalid, "365 days"},
		{"admin key past", func(c *Catalog) error {
			_, err := c.PutAdminKey(ctx, Local, "x", hashOf("x"), c.now().Add(-time.Hour))
			return err
		}, Invalid, "in the past"},
		{"admin key hash of api key", func(c *Catalog) error {
			_, err := c.PutAdminKey(ctx, Local, "x", hashOf("k1"), c.now().Add(time.Hour))
			return err
		}, Conflict, "same sha256"},
		{"admin key bad name", func(c *Catalog) error {
			_, err := c.PutAdminKey(ctx, Local, "x y", hashOf("x"), c.now().Add(time.Hour))
			return err
		}, Invalid, "invalid admin key name"},
		{"admin key revoke missing", func(c *Catalog) error { return c.RevokeAdminKey(ctx, Local, "zz") }, NotFound, ""},
		// admin accounts
		{"account bad hash", func(c *Catalog) error { return c.AddAdminAccount(ctx, Local, "ops", "plain", false) }, Invalid, "not a bcrypt hash"},
		{"account dup", func(c *Catalog) error { return c.AddAdminAccount(ctx, Local, "ops", testBcrypt, false) }, Conflict, ""},
		{"password missing account", func(c *Catalog) error {
			_, err := c.SetAdminPassword(ctx, Local, "admin.passwd", PasswordChange{Name: "zz", PasswordBcrypt: testBcrypt})
			return err
		}, NotFound, ""},
		{"password bad hash", func(c *Catalog) error {
			_, err := c.SetAdminPassword(ctx, Local, "admin.passwd", PasswordChange{Name: "ops", PasswordBcrypt: "x"})
			return err
		}, Invalid, "bcrypt"},
		{"password check refuses", func(c *Catalog) error {
			_, err := c.SetAdminPassword(ctx, Local, "admin.passwd", PasswordChange{Name: "ops", PasswordBcrypt: testBcrypt,
				Check: func(cur string) error {
					if cur != testBcrypt {
						return errf(Invalid, "check saw %q", cur)
					}
					return errf(Invalid, "the old password is wrong")
				}})
			return err
		}, Invalid, "the old password is wrong"},
		{"create with bad name", func(c *Catalog) error {
			_, err := c.SetAdminPassword(ctx, Local, "admin-password.reset", PasswordChange{Name: "a b", PasswordBcrypt: testBcrypt, Create: true})
			return err
		}, Invalid, "invalid admin account name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newCatalog(t)
			fixture(t, c)
			must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "notes/"}))
			must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "rest", Prefix: ""}))
			if err := c.AddAdminAccount(ctx, Local, "ops", testBcrypt, false); err != nil {
				t.Fatal(err)
			}
			before := state(t, c)
			err := tt.op(c)
			if KindOf(err) != tt.want {
				t.Fatalf("err = %v (kind %q), want kind %q", err, KindOf(err), tt.want)
			}
			if !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("err = %q, want it to mention %q", err, tt.msg)
			}
			if after := state(t, c); after != before {
				t.Errorf("a refused operation changed the catalog")
			}
		})
	}
}

func TestOperations(t *testing.T) {
	ctx := context.Background()
	c, clk := newCatalog(t)
	fixture(t, c)

	v := must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "recipes", Description: "cooking"}))
	if want := filepath.Join(c.DataDir(), VaultsDir, "recipes"); v.Dir != want {
		t.Errorf("default dir = %s, want %s", v.Dir, want)
	}
	if len(v.Spaces) != 0 {
		t.Errorf("a new vault has spaces: %v", v.Spaces)
	}
	elsewhere := filepath.Join(t.TempDir(), "outside")
	v2 := must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "outside", Dir: elsewhere}))
	if v2.Dir != elsewhere {
		t.Errorf("explicit dir = %s, want %s", v2.Dir, elsewhere)
	}
	clk.Add(time.Minute)
	v = must[Vault](t)(c.UpdateVault(ctx, admin, "recipes", "food"))
	if v.Description != "food" || !v.UpdatedAt.After(v.CreatedAt) {
		t.Errorf("update: %+v", v)
	}

	// Spaces: add, normalise, update (policy change drops the flag), remove.
	sp := must[Space](t)(c.AddSpace(ctx, admin, "recipes", Space{Name: "mine", Prefix: "mine", Write: WriteFlag, Flag: "allow_mine", Git: true, Description: "personal"}))
	if sp.Prefix != "mine/" {
		t.Errorf("prefix not normalised: %q", sp.Prefix)
	}
	gen := must[Space](t)(c.AddSpace(ctx, admin, "recipes", Space{Name: "gen", Prefix: "gen/", Write: WriteRegistered, Registered: []string{"gen/report", "GEN/report/"}}))
	if !reflect.DeepEqual(gen.Registered, []string{"gen/report/"}) {
		t.Errorf("registered = %v", gen.Registered)
	}
	sp = must[Space](t)(c.UpdateSpace(ctx, admin, "recipes", "mine", SpacePatch{Write: ptr(WriteAllow), SearchDefault: ptr(true)}))
	if sp.Write != WriteAllow || sp.Flag != "" || !sp.SearchDefault || !sp.Git || sp.Description != "personal" {
		t.Errorf("update space: %+v", sp)
	}
	snap := must[*Snapshot](t)(c.Load(ctx))
	rv, _ := snap.Vault("recipes")
	if len(rv.Spaces) != 2 || rv.Spaces[0].Name != "gen" || rv.Spaces[1].Name != "mine" {
		t.Fatalf("spaces = %+v", rv.Spaces)
	}
	must[Space](t)(c.RemoveSpace(ctx, admin, "recipes", "gen"))

	// Keys: bind, unbind, revoke; a disabled user shows on its keys.
	k := must[APIKey](t)(c.BindKey(ctx, admin, "alice", "k1", "recipes"))
	if !reflect.DeepEqual(k.Vaults, []string{"a", "recipes"}) {
		t.Errorf("bound vaults = %v", k.Vaults)
	}
	k = must[APIKey](t)(c.UnbindKey(ctx, admin, "alice", "k1", "a"))
	if !reflect.DeepEqual(k.Vaults, []string{"recipes"}) {
		t.Errorf("after unbind = %v", k.Vaults)
	}
	exp := clk.Now().Add(48 * time.Hour)
	must[APIKey](t)(c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "laptop", SHA256: strings.ToUpper(hashOf("laptop")), Vaults: []string{"b", "a"}, ExpiresAt: &exp}))
	must[User](t)(c.SetUserDisabled(ctx, admin, "bob", true))
	snap = must[*Snapshot](t)(c.Load(ctx))
	bk, ok := snap.Key("bob", "laptop")
	if !ok || bk.SHA256 != hashOf("laptop") || !bk.UserDisabled || !bk.ExpiresAt.Equal(exp) || !reflect.DeepEqual(bk.Vaults, []string{"a", "b"}) {
		t.Errorf("bob/laptop = %+v", bk)
	}
	if u, _ := snap.User("alice"); u.Keys != 2 {
		t.Errorf("alice has %d keys", u.Keys)
	}
	must[APIKey](t)(c.RevokeKey(ctx, admin, "bob", "laptop"))

	// Removing a vault with force unbinds; the definition comes back.
	must[Space](t)(c.AddSpace(ctx, admin, "b", Space{Name: "inbox", Prefix: "inbox/", Untrusted: true}))
	rm := must[RemovedVault](t)(c.RemoveVault(ctx, admin, "b", true))
	if !reflect.DeepEqual(rm.Unbound, []string{"alice/k2"}) || len(rm.Vault.Spaces) != 1 {
		t.Errorf("removed = %+v", rm)
	}

	// Admin keys: replace by name.
	replaced := must[bool](t)(c.PutAdminKey(ctx, Local, "root", hashOf("root2"), clk.Now().Add(MaxAdminKeyLifetime)))
	if !replaced {
		t.Error("same name did not replace")
	}
	if err := c.RevokeAdminKey(ctx, Local, "root"); err != nil {
		t.Fatal(err)
	}

	snap = must[*Snapshot](t)(c.Load(ctx))
	if _, ok := snap.Vault("b"); ok {
		t.Error("vault b still there")
	}
	if k, _ := snap.Key("alice", "k2"); !reflect.DeepEqual(k.Vaults, []string{"a"}) {
		t.Errorf("k2 vaults = %v", k.Vaults)
	}
	if len(snap.AdminKeys) != 0 {
		t.Errorf("admin keys = %v", snap.AdminKeys)
	}
}

// The audit log has one row per change, with op, target, actor and source,
// and never a key hash.
func TestAudit(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "s", Prefix: "s/"}))
	must[APIKey](t)(c.RevokeKey(ctx, admin, "alice", "k1"))
	if err := c.Record(ctx, Actor{Name: "ops", Source: "127.0.0.1"}, "backup", "a", map[string]any{"bytes": 10}); err != nil {
		t.Fatal(err)
	}
	entries := must[[]AuditEntry](t)(c.ListAudit(ctx, 100, 0))
	var got []string
	for _, e := range entries {
		got = append(got, e.Op+" "+e.Target+" "+e.Actor+" "+e.Source)
		for _, secret := range []string{hashOf("k1"), hashOf("k2"), hashOf("root")} {
			if strings.Contains(e.Detail, secret) {
				t.Errorf("audit %s %s holds a key hash: %s", e.Op, e.Target, e.Detail)
			}
		}
		if !json.Valid([]byte(e.Detail)) {
			t.Errorf("detail is not JSON: %s", e.Detail)
		}
	}
	want := []string{
		"backup a ops 127.0.0.1",
		"key.revoke alice/k1 root-key 127.0.0.1",
		"space.add a/s root-key 127.0.0.1",
		"admin-key.gen root local local",
		"key.add alice/k2 root-key 127.0.0.1",
		"key.add alice/k1 root-key 127.0.0.1",
		"user.add bob root-key 127.0.0.1",
		"user.add alice root-key 127.0.0.1",
		"vault.add b root-key 127.0.0.1",
		"vault.add a root-key 127.0.0.1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Paging.
	page := must[[]AuditEntry](t)(c.ListAudit(ctx, 3, entries[2].ID))
	if len(page) != 3 || page[0].ID != entries[3].ID {
		t.Fatalf("page = %+v", page)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(entries[4].Detail), &detail); err != nil || detail["vaults"] == nil {
		t.Errorf("key.add detail = %s", entries[4].Detail)
	}
}

func TestLegacyNamesAreReachable(t *testing.T) {
	// A caller name the strict rule refuses can still be found and revoked.
	ctx := context.Background()
	c, _ := newCatalog(t)
	s, err := ParseSeed("seed.yaml", []byte("callers:\n  - name: \"old client\"\n    token_sha256: \""+hashOf("old")+"\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Import(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RevokeKey(ctx, admin, "old client", "old client"); err != nil {
		t.Fatalf("revoke legacy key: %v", err)
	}
	if _, err := c.AddUser(ctx, admin, "new client"); KindOf(err) != Invalid {
		t.Fatalf("a new user with a legacy name: %v", err)
	}
}
