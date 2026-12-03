package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func strs(s ...string) *[]string {
	if s == nil {
		s = []string{}
	}
	return &s
}

func TestMigrationFromV1KeepsKeysUnrestricted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		migrations[0],
		`UPDATE schema_version SET version = 1`,
		`INSERT INTO vaults (id, name, dir, created_at, updated_at) VALUES (1, 'a', '` + filepath.Join(dir, "a") + `', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO users (id, name, created_at, updated_at) VALUES (1, 'alice', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO api_keys (id, user_id, name, sha256, created_at) VALUES (1, 1, 'k', '` + hashOf("k") + `', '2026-01-01T00:00:00Z')`,
		`INSERT INTO key_vaults (key_id, vault_id) VALUES (1, 1)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%.40s: %v", s, err)
		}
	}
	db.Close()

	c := openAt(t, dir, newClock().Now)
	snap := must[*Snapshot](t)(c.Load(context.Background()))
	k, ok := snap.Key("alice", "k")
	if !ok || k.WriteSpaces != nil || !reflect.DeepEqual(k.Vaults, []string{"a"}) {
		t.Fatalf("key after migration = %+v", k)
	}
	// The column rejects text that is not JSON.
	if _, err := c.db.Exec(`UPDATE key_vaults SET write_spaces = 'nope'`); err == nil {
		t.Error("write_spaces accepted invalid JSON")
	}
}

func TestSetKeyWriteSpaces(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "notes/"}))
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "inbox", Prefix: "inbox/"}))

	tests := []struct {
		name         string
		user, key, v string
		spaces       *[]string
		kind         Kind
		want         map[string][]string
	}{
		{"unknown space", "alice", "k2", "a", strs("nope"), Invalid, nil},
		{"duplicate space", "alice", "k2", "a", strs("notes", "notes"), Invalid, nil},
		{"vault without that space", "alice", "k2", "b", strs("notes"), Invalid, nil},
		{"unbound vault", "alice", "k1", "b", strs("notes"), NotFound, nil},
		{"unknown key", "alice", "zz", "a", strs("notes"), NotFound, nil},
		{"unknown vault", "alice", "k2", "zz", strs("notes"), NotFound, nil},
		{"sorted", "alice", "k2", "a", strs("notes", "inbox"), "", map[string][]string{"a": {"inbox", "notes"}}},
		{"root name accepted", "alice", "k2", "a", strs("root"), "", map[string][]string{"a": {"root"}}},
		{"empty is read-only", "alice", "k2", "a", strs(), "", map[string][]string{"a": {}}},
		{"nil clears", "alice", "k2", "a", nil, "", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := state(t, c)
			k, err := c.SetKeyWriteSpaces(ctx, admin, tc.user, tc.key, tc.v, tc.spaces)
			if tc.kind != "" {
				if KindOf(err) != tc.kind {
					t.Fatalf("err = %v, want kind %s", err, tc.kind)
				}
				if state(t, c) != before {
					t.Error("a refused change altered the catalog")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(k.WriteSpaces, tc.want) {
				t.Errorf("WriteSpaces = %#v, want %#v", k.WriteSpaces, tc.want)
			}
			snap := must[*Snapshot](t)(c.Load(ctx))
			got, _ := snap.Key(tc.user, tc.key)
			if !reflect.DeepEqual(got.WriteSpaces, tc.want) {
				t.Errorf("loaded WriteSpaces = %#v, want %#v", got.WriteSpaces, tc.want)
			}
		})
	}
}

func TestSetKeyWriteSpacesRootReplacedBySpaceWithEmptyPrefix(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "top", Prefix: ""}))
	if _, err := c.SetKeyWriteSpaces(ctx, admin, "alice", "k1", "a", strs("root")); KindOf(err) != Invalid {
		t.Errorf("root accepted although a space has the empty prefix: %v", err)
	}
	if _, err := c.SetKeyWriteSpaces(ctx, admin, "alice", "k1", "a", strs("top")); err != nil {
		t.Errorf("the fallback space's own name: %v", err)
	}
}

func TestAddKeyWithWriteSpaces(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "notes/"}))

	before := state(t, c)
	_, err := c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "bot", SHA256: hashOf("bot"), Vaults: []string{"a", "b"}, WriteSpaces: strs("notes")})
	if KindOf(err) != Invalid {
		t.Fatalf("err = %v, want Invalid (vault b has no space notes)", err)
	}
	if state(t, c) != before {
		t.Error("a refused AddKey changed the catalog")
	}
	snap := must[*Snapshot](t)(c.Load(ctx))
	if _, ok := snap.Key("bob", "bot"); ok {
		t.Error("key was created")
	}

	k := must[APIKey](t)(c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "bot", SHA256: hashOf("bot"), Vaults: []string{"a", "b"}, WriteSpaces: strs("root")}))
	if !reflect.DeepEqual(k.WriteSpaces, map[string][]string{"a": {"root"}, "b": {"root"}}) {
		t.Errorf("WriteSpaces = %#v", k.WriteSpaces)
	}
	ro := must[APIKey](t)(c.AddKey(ctx, admin, KeyInput{User: "bob", Name: "ro", SHA256: hashOf("ro"), Vaults: []string{"a"}, WriteSpaces: strs()}))
	if v, ok := ro.WriteSpaces["a"]; !ok || v == nil || len(v) != 0 {
		t.Errorf("read-only key WriteSpaces = %#v", ro.WriteSpaces)
	}
}

func TestKeyScopeAuditAndUnbindReset(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "notes/"}))

	must[APIKey](t)(c.SetKeyWriteSpaces(ctx, admin, "alice", "k2", "a", strs("notes")))
	must[APIKey](t)(c.SetKeyWriteSpaces(ctx, admin, "alice", "k2", "a", nil))
	entries := must[[]AuditEntry](t)(c.ListAudit(ctx, 2, 0))
	if entries[1].Op != "key.scope" || entries[1].Target != "alice/k2:a" {
		t.Fatalf("audit row = %+v", entries[1])
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(entries[1].Detail), &d); err != nil || d["vault"] != "a" || !reflect.DeepEqual(d["write_spaces"], []any{"notes"}) {
		t.Errorf("detail = %s (%v)", entries[1].Detail, err)
	}
	if err := json.Unmarshal([]byte(entries[0].Detail), &d); err != nil || d["write_spaces"] != nil {
		t.Errorf("detail of the lifted limit = %s (%v)", entries[0].Detail, err)
	}

	must[APIKey](t)(c.SetKeyWriteSpaces(ctx, admin, "alice", "k2", "a", strs("notes")))
	must[APIKey](t)(c.UnbindKey(ctx, admin, "alice", "k2", "a"))
	k := must[APIKey](t)(c.BindKey(ctx, admin, "alice", "k2", "a"))
	if k.WriteSpaces != nil {
		t.Errorf("rebinding kept the scope: %#v", k.WriteSpaces)
	}
}

func TestRemovedSpaceStaysInScope(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	must[Space](t)(c.AddSpace(ctx, admin, "a", Space{Name: "notes", Prefix: "notes/"}))
	must[APIKey](t)(c.SetKeyWriteSpaces(ctx, admin, "alice", "k1", "a", strs("notes")))
	must[Space](t)(c.RemoveSpace(ctx, admin, "a", "notes"))
	snap := must[*Snapshot](t)(c.Load(ctx))
	k, _ := snap.Key("alice", "k1")
	if !reflect.DeepEqual(k.WriteSpaces, map[string][]string{"a": {"notes"}}) {
		t.Errorf("scope = %#v; it must not cascade", k.WriteSpaces)
	}
}
