package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/space"
)

// Tx is the write transaction of one Change. Its methods validate, change the
// tables and fail with an *Error that names the broken rule.
type Tx struct {
	c     *Catalog
	tx    *sql.Tx
	ctx   context.Context
	now   time.Time
	loose bool // seed import: names and spaces of a legacy config
}

// Now is the time of the change.
func (t *Tx) Now() time.Time { return t.now }

func (t *Tx) exec(q string, args ...any) (sql.Result, error) {
	r, err := t.tx.ExecContext(t.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return r, nil
}

// id returns the id of the row found by q, or 0.
func (t *Tx) id(q string, args ...any) (int64, error) {
	var id int64
	err := t.tx.QueryRowContext(t.ctx, q, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("catalog: %w", err)
	}
	return id, nil
}

func (t *Tx) count(q string, args ...any) (int, error) {
	var n int
	if err := t.tx.QueryRowContext(t.ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("catalog: %w", err)
	}
	return n, nil
}

func (t *Tx) strings(q string, args ...any) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("catalog: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (t *Tx) ts() string { return fmtTime(t.now) }

// Snapshot reads the catalog as this transaction sees it.
func (t *Tx) Snapshot() (*Snapshot, error) { return loadSnapshot(t.ctx, t.tx) }

// Empty reports whether the catalog holds nothing (see Snapshot.Empty).
func (t *Tx) Empty() (bool, error) {
	n, err := t.count(`SELECT (SELECT count(*) FROM vaults) + (SELECT count(*) FROM users) + (SELECT count(*) FROM api_keys)
		+ (SELECT count(*) FROM admin_keys) + (SELECT count(*) FROM admin_accounts)`)
	return n == 0, err
}

// ---- vaults ----

// VaultInput describes a new vault. Dir defaults to <data dir>/vaults/<Name>.
type VaultInput struct {
	Name, Description, Dir string
}

func (t *Tx) vaultID(name string) (int64, error) {
	id, err := t.id(`SELECT id FROM vaults WHERE name = ?`, name)
	if err == nil && id == 0 {
		return 0, errf(NotFound, "no vault %q", name)
	}
	return id, err
}

// AddVault creates a vault. It has no spaces: the whole vault is one area.
func (t *Tx) AddVault(in VaultInput) (Vault, error) {
	if err := checkVaultName(in.Name); err != nil {
		return Vault{}, err
	}
	if err := checkText("description", in.Description); err != nil {
		return Vault{}, err
	}
	if id, err := t.id(`SELECT id FROM vaults WHERE name = ?`, in.Name); err != nil {
		return Vault{}, err
	} else if id != 0 {
		return Vault{}, errf(Conflict, "vault %q already exists", in.Name)
	}
	dir := in.Dir
	if dir == "" {
		dir = filepath.Join(t.c.dataDir, VaultsDir, in.Name)
	}
	if strings.ContainsRune(dir, 0) {
		return Vault{}, errf(Invalid, "vault %q: invalid directory", in.Name)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Vault{}, errf(Invalid, "vault %q: directory: %v", in.Name, err)
	}
	if contains(dir, t.c.dataDir) {
		return Vault{}, errf(Invalid, "vault %q: its directory %s is or contains the data directory %s, which holds the catalog (key and password hashes); "+
			"a vault lives in its own directory, by default %s", in.Name, dir, t.c.dataDir, filepath.Join(t.c.dataDir, VaultsDir, in.Name))
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT name, dir FROM vaults`)
	if err != nil {
		return Vault{}, fmt.Errorf("catalog: %w", err)
	}
	type nd struct{ name, dir string }
	var others []nd
	for rows.Next() {
		var o nd
		if err := rows.Scan(&o.name, &o.dir); err != nil {
			rows.Close()
			return Vault{}, fmt.Errorf("catalog: %w", err)
		}
		others = append(others, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Vault{}, fmt.Errorf("catalog: %w", err)
	}
	for _, o := range others {
		if DirsOverlap(dir, o.dir) {
			return Vault{}, errf(Invalid, "vaults %q and %q would have equal or nested directories (%s, %s)", o.name, in.Name, o.dir, dir)
		}
	}
	if _, err := t.exec(`INSERT INTO vaults (name, description, dir, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		in.Name, in.Description, dir, t.ts(), t.ts()); err != nil {
		return Vault{}, err
	}
	return Vault{Name: in.Name, Description: in.Description, Dir: dir, Spaces: []Space{}, CreatedAt: t.now, UpdatedAt: t.now}, nil
}

// UpdateVault sets the description of a vault.
func (t *Tx) UpdateVault(name, description string) (Vault, error) {
	if err := checkText("description", description); err != nil {
		return Vault{}, err
	}
	id, err := t.vaultID(name)
	if err != nil {
		return Vault{}, err
	}
	if _, err := t.exec(`UPDATE vaults SET description = ?, updated_at = ? WHERE id = ?`, description, t.ts(), id); err != nil {
		return Vault{}, err
	}
	return t.vault(name)
}

func (t *Tx) vault(name string) (Vault, error) {
	s, err := t.Snapshot()
	if err != nil {
		return Vault{}, err
	}
	v, ok := s.Vault(name)
	if !ok {
		return Vault{}, errf(NotFound, "no vault %q", name)
	}
	return *v, nil
}

// RemovedVault is the result of RemoveVault: the definition that was removed
// and the keys that were unbound from it ("user/key").
type RemovedVault struct {
	Vault   Vault    `json:"vault"`
	Unbound []string `json:"unbound"`
}

// RemoveVault removes a vault and its spaces from the catalog; its directory
// is not touched. Keys still bound to it make this a Conflict unless force,
// which unbinds them first; a key that would be left without a vault makes it
// Invalid.
func (t *Tx) RemoveVault(name string, force bool) (RemovedVault, error) {
	v, err := t.vault(name)
	if err != nil {
		return RemovedVault{}, err
	}
	id, err := t.vaultID(name)
	if err != nil {
		return RemovedVault{}, err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT u.name, k.name, (SELECT count(*) FROM key_vaults x WHERE x.key_id = k.id)
		FROM key_vaults kv JOIN api_keys k ON k.id = kv.key_id JOIN users u ON u.id = k.user_id
		WHERE kv.vault_id = ? ORDER BY u.name, k.name`, id)
	if err != nil {
		return RemovedVault{}, fmt.Errorf("catalog: %w", err)
	}
	var bound, stranded []string
	for rows.Next() {
		var u, k string
		var n int
		if err := rows.Scan(&u, &k, &n); err != nil {
			rows.Close()
			return RemovedVault{}, fmt.Errorf("catalog: %w", err)
		}
		bound = append(bound, u+"/"+k)
		if n == 1 {
			stranded = append(stranded, u+"/"+k)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RemovedVault{}, fmt.Errorf("catalog: %w", err)
	}
	if len(bound) > 0 && !force {
		return RemovedVault{}, errf(Conflict, "keys are still bound to vault %q: %s (retry with force to unbind them)", name, strings.Join(bound, ", "))
	}
	if len(stranded) > 0 {
		return RemovedVault{}, errf(Invalid, "removing vault %q would leave keys with no vault: %s; revoke them or bind another vault first", name, strings.Join(stranded, ", "))
	}
	if _, err := t.exec(`DELETE FROM key_vaults WHERE vault_id = ?`, id); err != nil {
		return RemovedVault{}, err
	}
	if _, err := t.exec(`DELETE FROM vaults WHERE id = ?`, id); err != nil {
		return RemovedVault{}, err
	}
	if bound == nil {
		bound = []string{}
	}
	return RemovedVault{Vault: v, Unbound: bound}, nil
}

// ---- spaces ----

func (t *Tx) spaceRow(vaultID int64, vault, name string) (int64, error) {
	id, err := t.id(`SELECT id FROM spaces WHERE vault_id = ? AND name = ?`, vaultID, name)
	if err == nil && id == 0 {
		return 0, errf(NotFound, "vault %q has no space %q", vault, name)
	}
	return id, err
}

// checkSpaceUnique reports a Conflict when another space of the vault has the
// name or (case-insensitively) the prefix. self is the row being updated, or 0.
func (t *Tx) checkSpaceUnique(vaultID, self int64, vault string, s Space) error {
	if id, err := t.id(`SELECT id FROM spaces WHERE vault_id = ? AND name = ? AND id != ?`, vaultID, s.Name, self); err != nil {
		return err
	} else if id != 0 {
		return errf(Conflict, "vault %q already has a space %q", vault, s.Name)
	}
	var other string
	err := t.tx.QueryRowContext(t.ctx, `SELECT name FROM spaces WHERE vault_id = ? AND lower(prefix) = lower(?) AND id != ?`, vaultID, s.Prefix, self).Scan(&other)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("catalog: %w", err)
	case s.Prefix == "":
		return errf(Conflict, "vault %q already has a fallback space (empty prefix): %q", vault, other)
	}
	return errf(Conflict, "vault %q: space %q already has the prefix %q", vault, other, s.Prefix)
}

// AddSpace adds a space to a vault.
func (t *Tx) AddSpace(vault string, s Space) (Space, error) {
	vid, err := t.vaultID(vault)
	if err != nil {
		return Space{}, err
	}
	if s, err = normSpace(s, t.loose); err != nil {
		return Space{}, err
	}
	if err := t.checkSpaceUnique(vid, 0, vault, s); err != nil {
		return Space{}, err
	}
	if _, err := t.exec(`INSERT INTO spaces (vault_id, name, prefix, write, flag, registered, git, search_default, untrusted,
		description, commit_prefix, required_fields, stale_days, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		vid, s.Name, s.Prefix, string(s.Write), s.Flag, marshalList(s.Registered), s.Git, s.SearchDefault, s.Untrusted,
		s.Description, s.CommitPrefix, marshalList(s.RequiredFields), s.StaleDays, t.ts(), t.ts()); err != nil {
		return Space{}, err
	}
	if err := t.touchVault(vid); err != nil {
		return Space{}, err
	}
	return s, nil
}

func (t *Tx) touchVault(id int64) error {
	_, err := t.exec(`UPDATE vaults SET updated_at = ? WHERE id = ?`, t.ts(), id)
	return err
}

// SpacePatch changes some fields of a space; nil fields stay as they are.
// Changing the write policy away from flag or registered drops the flag or the
// registered directories unless the patch sets them.
type SpacePatch struct {
	Prefix         *string
	Write          *WritePolicy
	Flag           *string
	Registered     *[]string
	Git            *bool
	SearchDefault  *bool
	Untrusted      *bool
	Description    *string
	CommitPrefix   *string
	RequiredFields *[]string
	StaleDays      *int
}

func (t *Tx) space(vault, name string) (Space, error) {
	v, err := t.vault(vault)
	if err != nil {
		return Space{}, err
	}
	for _, s := range v.Spaces {
		if s.Name == name {
			return s, nil
		}
	}
	return Space{}, errf(NotFound, "vault %q has no space %q", vault, name)
}

// UpdateSpace changes a space.
func (t *Tx) UpdateSpace(vault, name string, p SpacePatch) (Space, error) {
	vid, err := t.vaultID(vault)
	if err != nil {
		return Space{}, err
	}
	sid, err := t.spaceRow(vid, vault, name)
	if err != nil {
		return Space{}, err
	}
	s, err := t.space(vault, name)
	if err != nil {
		return Space{}, err
	}
	if p.Write != nil && *p.Write != s.Write {
		s.Write = *p.Write
		if s.Write != WriteFlag && p.Flag == nil {
			s.Flag = ""
		}
		if s.Write != WriteRegistered && p.Registered == nil {
			s.Registered = nil
		}
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&s.Prefix, p.Prefix)
	set(&s.Flag, p.Flag)
	set(&s.Description, p.Description)
	set(&s.CommitPrefix, p.CommitPrefix)
	for _, b := range []struct {
		dst *bool
		v   *bool
	}{{&s.Git, p.Git}, {&s.SearchDefault, p.SearchDefault}, {&s.Untrusted, p.Untrusted}} {
		if b.v != nil {
			*b.dst = *b.v
		}
	}
	if p.Registered != nil {
		s.Registered = *p.Registered
	}
	if p.RequiredFields != nil {
		s.RequiredFields = *p.RequiredFields
	}
	if p.StaleDays != nil {
		s.StaleDays = *p.StaleDays
	}
	if s, err = normSpace(s, t.loose); err != nil {
		return Space{}, err
	}
	if err := t.checkSpaceUnique(vid, sid, vault, s); err != nil {
		return Space{}, err
	}
	if _, err := t.exec(`UPDATE spaces SET prefix = ?, write = ?, flag = ?, registered = ?, git = ?, search_default = ?, untrusted = ?,
		description = ?, commit_prefix = ?, required_fields = ?, stale_days = ?, updated_at = ? WHERE id = ?`,
		s.Prefix, string(s.Write), s.Flag, marshalList(s.Registered), s.Git, s.SearchDefault, s.Untrusted,
		s.Description, s.CommitPrefix, marshalList(s.RequiredFields), s.StaleDays, t.ts(), sid); err != nil {
		return Space{}, err
	}
	if err := t.touchVault(vid); err != nil {
		return Space{}, err
	}
	return s, nil
}

// RemoveSpace removes a space from a vault. The notes stay; they fall to the
// remaining spaces (or the fallback).
func (t *Tx) RemoveSpace(vault, name string) (Space, error) {
	vid, err := t.vaultID(vault)
	if err != nil {
		return Space{}, err
	}
	s, err := t.space(vault, name)
	if err != nil {
		return Space{}, err
	}
	if _, err := t.exec(`DELETE FROM spaces WHERE vault_id = ? AND name = ?`, vid, name); err != nil {
		return Space{}, err
	}
	if err := t.touchVault(vid); err != nil {
		return Space{}, err
	}
	return s, nil
}

// ---- users ----

func (t *Tx) userID(name string) (int64, error) {
	id, err := t.id(`SELECT id FROM users WHERE name = ?`, name)
	if err == nil && id == 0 {
		return 0, errf(NotFound, "no user %q (create it with user add)", name)
	}
	return id, err
}

// AddUser creates a user without keys.
func (t *Tx) AddUser(name string) (User, error) {
	if err := checkName("user", name, t.loose); err != nil {
		return User{}, err
	}
	if id, err := t.id(`SELECT id FROM users WHERE name = ?`, name); err != nil {
		return User{}, err
	} else if id != 0 {
		return User{}, errf(Conflict, "user %q already exists", name)
	}
	if _, err := t.exec(`INSERT INTO users (name, disabled, created_at, updated_at) VALUES (?, 0, ?, ?)`, name, t.ts(), t.ts()); err != nil {
		return User{}, err
	}
	return User{Name: name, CreatedAt: t.now, UpdatedAt: t.now}, nil
}

// SetUserDisabled disables or enables a user; a disabled user's keys fail
// authentication.
func (t *Tx) SetUserDisabled(name string, disabled bool) (User, error) {
	id, err := t.userID(name)
	if err != nil {
		return User{}, err
	}
	if _, err := t.exec(`UPDATE users SET disabled = ?, updated_at = ? WHERE id = ?`, disabled, t.ts(), id); err != nil {
		return User{}, err
	}
	s, err := t.Snapshot()
	if err != nil {
		return User{}, err
	}
	u, _ := s.User(name)
	return *u, nil
}

// ---- API keys ----

// KeyInput describes a new API key.
type KeyInput struct {
	User, Name string
	SHA256     string   // of the key; the key itself is never stored
	Vaults     []string // at least one
	ExpiresAt  *time.Time
	// WriteSpaces limits the spaces the key may write in every vault of
	// Vaults; nil = unrestricted, empty = read-only.
	WriteSpaces *[]string
}

func (t *Tx) keyID(user, name string) (int64, error) {
	uid, err := t.userID(user)
	if err != nil {
		return 0, err
	}
	id, err := t.id(`SELECT id FROM api_keys WHERE user_id = ? AND name = ?`, uid, name)
	if err == nil && id == 0 {
		return 0, errf(NotFound, "user %q has no key %q", user, name)
	}
	return id, err
}

// checkHashFree reports a Conflict when an API key or admin key already has h.
func (t *Tx) checkHashFree(h string) error {
	n, err := t.count(`SELECT (SELECT count(*) FROM api_keys WHERE sha256 = ?) + (SELECT count(*) FROM admin_keys WHERE sha256 = ?)`, h, h)
	if err != nil {
		return err
	}
	if n > 0 {
		return errf(Conflict, "another key has the same sha256")
	}
	return nil
}

// AddKey adds an API key to a user, bound to at least one vault.
func (t *Tx) AddKey(in KeyInput) (APIKey, error) {
	if err := checkName("key", in.Name, t.loose); err != nil {
		return APIKey{}, err
	}
	h, err := normHash("key "+in.User+"/"+in.Name, in.SHA256)
	if err != nil {
		return APIKey{}, err
	}
	if len(in.Vaults) == 0 {
		return APIKey{}, errf(Invalid, "key %s/%s needs at least one vault", in.User, in.Name)
	}
	if in.ExpiresAt != nil && !t.loose && !in.ExpiresAt.After(t.now) {
		return APIKey{}, errf(Invalid, "key %s/%s: expiry %s is in the past", in.User, in.Name, in.ExpiresAt.UTC().Format(time.RFC3339))
	}
	uid, err := t.userID(in.User)
	if err != nil {
		return APIKey{}, err
	}
	if id, err := t.id(`SELECT id FROM api_keys WHERE user_id = ? AND name = ?`, uid, in.Name); err != nil {
		return APIKey{}, err
	} else if id != 0 {
		return APIKey{}, errf(Conflict, "user %q already has a key %q", in.User, in.Name)
	}
	if err := t.checkHashFree(h); err != nil {
		return APIKey{}, err
	}
	vids := make([]int64, 0, len(in.Vaults))
	seen := map[string]bool{}
	for _, v := range in.Vaults {
		if seen[v] {
			return APIKey{}, errf(Invalid, "key %s/%s binds vault %q twice", in.User, in.Name, v)
		}
		seen[v] = true
		id, err := t.vaultID(v)
		if err != nil {
			return APIKey{}, err
		}
		vids = append(vids, id)
	}
	scopes := make([]any, len(vids))
	for i, vid := range vids {
		if scopes[i], err = t.scopeValue(vid, in.Vaults[i], in.WriteSpaces); err != nil {
			return APIKey{}, err
		}
	}
	var exp any
	if in.ExpiresAt != nil {
		exp = fmtTime(*in.ExpiresAt)
	}
	r, err := t.exec(`INSERT INTO api_keys (user_id, name, sha256, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`, uid, in.Name, h, exp, t.ts())
	if err != nil {
		return APIKey{}, err
	}
	kid, err := r.LastInsertId()
	if err != nil {
		return APIKey{}, fmt.Errorf("catalog: %w", err)
	}
	for i, vid := range vids {
		if _, err := t.exec(`INSERT INTO key_vaults (key_id, vault_id, write_spaces) VALUES (?, ?, ?)`, kid, vid, scopes[i]); err != nil {
			return APIKey{}, err
		}
	}
	return t.key(in.User, in.Name)
}

func (t *Tx) key(user, name string) (APIKey, error) {
	s, err := t.Snapshot()
	if err != nil {
		return APIKey{}, err
	}
	k, ok := s.Key(user, name)
	if !ok {
		return APIKey{}, errf(NotFound, "user %q has no key %q", user, name)
	}
	return *k, nil
}

// BindKey binds a key to one more vault.
func (t *Tx) BindKey(user, name, vault string) (APIKey, error) {
	kid, err := t.keyID(user, name)
	if err != nil {
		return APIKey{}, err
	}
	vid, err := t.vaultID(vault)
	if err != nil {
		return APIKey{}, err
	}
	if n, err := t.count(`SELECT count(*) FROM key_vaults WHERE key_id = ? AND vault_id = ?`, kid, vid); err != nil {
		return APIKey{}, err
	} else if n > 0 {
		return APIKey{}, errf(Conflict, "key %s/%s is already bound to %q", user, name, vault)
	}
	if _, err := t.exec(`INSERT INTO key_vaults (key_id, vault_id) VALUES (?, ?)`, kid, vid); err != nil {
		return APIKey{}, err
	}
	return t.key(user, name)
}

// UnbindKey unbinds a key from a vault; a key keeps at least one vault.
func (t *Tx) UnbindKey(user, name, vault string) (APIKey, error) {
	kid, err := t.keyID(user, name)
	if err != nil {
		return APIKey{}, err
	}
	vid, err := t.vaultID(vault)
	if err != nil {
		return APIKey{}, err
	}
	bound, err := t.strings(`SELECT v.name FROM key_vaults kv JOIN vaults v ON v.id = kv.vault_id WHERE kv.key_id = ?`, kid)
	if err != nil {
		return APIKey{}, err
	}
	switch {
	case !slices.Contains(bound, vault):
		return APIKey{}, errf(NotFound, "key %s/%s is not bound to %q", user, name, vault)
	case len(bound) == 1:
		return APIKey{}, errf(Invalid, "key %s/%s is bound to %q only; a key keeps at least one vault (revoke it instead)", user, name, vault)
	}
	if _, err := t.exec(`DELETE FROM key_vaults WHERE key_id = ? AND vault_id = ?`, kid, vid); err != nil {
		return APIKey{}, err
	}
	return t.key(user, name)
}

// scopeValue validates a write scope against the spaces of vault vid and
// returns the column value: nil (NULL) for no limit, else sorted JSON.
func (t *Tx) scopeValue(vid int64, vault string, spaces *[]string) (any, error) {
	if spaces == nil {
		return nil, nil
	}
	names, err := t.strings(`SELECT name FROM spaces WHERE vault_id = ?`, vid)
	if err != nil {
		return nil, err
	}
	// Same space set the running vault builds: the root fallback exists unless
	// a space with an empty prefix replaces it (then that space's name counts).
	hasRootSpace, err := t.count(`SELECT count(*) FROM spaces WHERE vault_id = ? AND prefix = ''`, vid)
	if err != nil {
		return nil, err
	}
	if hasRootSpace == 0 {
		names = append(names, space.RootName)
	}
	sort.Strings(names)
	got := make([]string, 0, len(*spaces))
	seen := map[string]bool{}
	for _, n := range *spaces {
		if seen[n] {
			return nil, errf(Invalid, "write scope names space %q twice", n)
		}
		seen[n] = true
		if !slices.Contains(names, n) {
			return nil, errf(Invalid, "vault %q has no space %q; its spaces are: %s", vault, n, strings.Join(names, ", "))
		}
		got = append(got, n)
	}
	sort.Strings(got)
	return marshalList(got), nil
}

// SetKeyWriteSpaces sets the spaces a key may write in a vault it is bound to:
// nil lifts the limit, an empty list makes the key read-only there. Removing a
// space later does not edit the scope; a scope naming a space that no longer
// exists matches nothing. Unbinding a vault drops its scope, so binding it
// again is unrestricted.
func (t *Tx) SetKeyWriteSpaces(user, name, vault string, spaces *[]string) (APIKey, error) {
	kid, err := t.keyID(user, name)
	if err != nil {
		return APIKey{}, err
	}
	vid, err := t.vaultID(vault)
	if err != nil {
		return APIKey{}, err
	}
	if n, err := t.count(`SELECT count(*) FROM key_vaults WHERE key_id = ? AND vault_id = ?`, kid, vid); err != nil {
		return APIKey{}, err
	} else if n == 0 {
		return APIKey{}, errf(NotFound, "key %s/%s is not bound to %q", user, name, vault)
	}
	val, err := t.scopeValue(vid, vault, spaces)
	if err != nil {
		return APIKey{}, err
	}
	if _, err := t.exec(`UPDATE key_vaults SET write_spaces = ? WHERE key_id = ? AND vault_id = ?`, val, kid, vid); err != nil {
		return APIKey{}, err
	}
	return t.key(user, name)
}

// RevokeKey deletes a key. It returns the key as it was.
func (t *Tx) RevokeKey(user, name string) (APIKey, error) {
	kid, err := t.keyID(user, name)
	if err != nil {
		return APIKey{}, err
	}
	k, err := t.key(user, name)
	if err != nil {
		return APIKey{}, err
	}
	if _, err := t.exec(`DELETE FROM api_keys WHERE id = ?`, kid); err != nil {
		return APIKey{}, err
	}
	return k, nil
}

// ---- admin keys ----

// PutAdminKey stores an admin key; one with the same name is replaced. The
// expiry is required and at most MaxAdminKeyLifetime ahead.
func (t *Tx) PutAdminKey(name, sha256hex string, expires time.Time) (replaced bool, err error) {
	if err := checkName("admin key", name, false); err != nil {
		return false, err
	}
	h, err := normHash("admin key "+name, sha256hex)
	if err != nil {
		return false, err
	}
	if expires.IsZero() {
		return false, errf(Invalid, "admin key %s needs an expiry", name)
	}
	if expires.After(t.now.Add(MaxAdminKeyLifetime)) {
		return false, errf(Invalid, "admin key %s expires more than 365 days ahead", name)
	}
	if !t.loose && !expires.After(t.now) {
		return false, errf(Invalid, "admin key %s: expiry %s is in the past", name, expires.UTC().Format(time.RFC3339))
	}
	old, err := t.id(`SELECT id FROM admin_keys WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	if old != 0 {
		if _, err := t.exec(`DELETE FROM admin_keys WHERE id = ?`, old); err != nil {
			return false, err
		}
	}
	if err := t.checkHashFree(h); err != nil {
		return false, err
	}
	if _, err := t.exec(`INSERT INTO admin_keys (name, sha256, expires_at, created_at) VALUES (?, ?, ?, ?)`, name, h, fmtTime(expires), t.ts()); err != nil {
		return false, err
	}
	if err := t.setMeta(metaHadAdminCredential, "1"); err != nil {
		return false, err
	}
	return old != 0, nil
}

// RevokeAdminKey deletes an admin key.
func (t *Tx) RevokeAdminKey(name string) error {
	r, err := t.exec(`DELETE FROM admin_keys WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errf(NotFound, "no admin key named %q", name)
	}
	return nil
}

// ---- admin accounts ----

func checkBcrypt(name, hash string) error {
	if !bcryptRE.MatchString(hash) {
		return errf(Invalid, "admin account %s: the password hash is not a bcrypt hash", name)
	}
	return nil
}

// AddAdminAccount creates an admin account with a bcrypt password hash.
func (t *Tx) AddAdminAccount(name, passwordBcrypt string, mustChange bool) (AdminAccount, error) {
	if err := checkName("admin account", name, false); err != nil {
		return AdminAccount{}, err
	}
	if err := checkBcrypt(name, passwordBcrypt); err != nil {
		return AdminAccount{}, err
	}
	if id, err := t.id(`SELECT id FROM admin_accounts WHERE name = ?`, name); err != nil {
		return AdminAccount{}, err
	} else if id != 0 {
		return AdminAccount{}, errf(Conflict, "admin account %q already exists", name)
	}
	if _, err := t.exec(`INSERT INTO admin_accounts (name, password_bcrypt, must_change_password, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		name, passwordBcrypt, mustChange, t.ts(), t.ts()); err != nil {
		return AdminAccount{}, err
	}
	if err := t.setMeta(metaHadAdminCredential, "1"); err != nil {
		return AdminAccount{}, err
	}
	return AdminAccount{Name: name, PasswordBcrypt: passwordBcrypt, MustChangePassword: mustChange, CreatedAt: t.now, UpdatedAt: t.now}, nil
}

// SetAdminPassword replaces the password hash of an admin account.
func (t *Tx) SetAdminPassword(name, passwordBcrypt string, mustChange bool) error {
	if err := checkBcrypt(name, passwordBcrypt); err != nil {
		return err
	}
	r, err := t.exec(`UPDATE admin_accounts SET password_bcrypt = ?, must_change_password = ?, updated_at = ? WHERE name = ?`,
		passwordBcrypt, mustChange, t.ts(), name)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errf(NotFound, "no admin account %q", name)
	}
	return nil
}

// HasAdminCredential reports whether any admin key or admin account exists.
func (t *Tx) HasAdminCredential() (bool, error) {
	n, err := t.count(`SELECT (SELECT count(*) FROM admin_keys) + (SELECT count(*) FROM admin_accounts)`)
	return n > 0, err
}

// ---- one-call operations ----
//
// Each runs one Change with its op name, target and an audit detail that
// holds no secret.

// AddVault creates a vault (op vault.add).
func (c *Catalog) AddVault(ctx context.Context, a Actor, in VaultInput) (Vault, error) {
	var out Vault
	_, err := c.Change(ctx, a, "vault.add", in.Name, func(t *Tx) (any, error) {
		var err error
		out, err = t.AddVault(in)
		return map[string]any{"dir": out.Dir, "description": out.Description}, err
	})
	return out, err
}

// UpdateVault sets a vault's description (op vault.update).
func (c *Catalog) UpdateVault(ctx context.Context, a Actor, name, description string) (Vault, error) {
	var out Vault
	_, err := c.Change(ctx, a, "vault.update", name, func(t *Tx) (any, error) {
		var err error
		out, err = t.UpdateVault(name, description)
		return map[string]any{"description": description}, err
	})
	return out, err
}

// RemoveVault removes a vault from the catalog (op vault.remove). The audit
// detail keeps the whole definition, spaces included.
func (c *Catalog) RemoveVault(ctx context.Context, a Actor, name string, force bool) (RemovedVault, error) {
	var out RemovedVault
	_, err := c.Change(ctx, a, "vault.remove", name, func(t *Tx) (any, error) {
		var err error
		out, err = t.RemoveVault(name, force)
		return map[string]any{"removed": out.Vault, "unbound": out.Unbound, "force": force}, err
	})
	return out, err
}

// AddSpace adds a space to a vault (op space.add, target vault/space).
func (c *Catalog) AddSpace(ctx context.Context, a Actor, vault string, s Space) (Space, error) {
	var out Space
	_, err := c.Change(ctx, a, "space.add", vault+"/"+s.Name, func(t *Tx) (any, error) {
		var err error
		out, err = t.AddSpace(vault, s)
		return map[string]any{"space": out}, err
	})
	return out, err
}

// UpdateSpace changes a space (op space.update). The detail has the space
// before and after.
func (c *Catalog) UpdateSpace(ctx context.Context, a Actor, vault, name string, p SpacePatch) (Space, error) {
	var out Space
	_, err := c.Change(ctx, a, "space.update", vault+"/"+name, func(t *Tx) (any, error) {
		before, err := t.space(vault, name)
		if err != nil {
			return nil, err
		}
		out, err = t.UpdateSpace(vault, name, p)
		return map[string]any{"before": before, "after": out}, err
	})
	return out, err
}

// RemoveSpace removes a space (op space.remove). The detail keeps it.
func (c *Catalog) RemoveSpace(ctx context.Context, a Actor, vault, name string) (Space, error) {
	var out Space
	_, err := c.Change(ctx, a, "space.remove", vault+"/"+name, func(t *Tx) (any, error) {
		var err error
		out, err = t.RemoveSpace(vault, name)
		return map[string]any{"removed": out}, err
	})
	return out, err
}

// AddUser creates a user (op user.add).
func (c *Catalog) AddUser(ctx context.Context, a Actor, name string) (User, error) {
	var out User
	_, err := c.Change(ctx, a, "user.add", name, func(t *Tx) (any, error) {
		var err error
		out, err = t.AddUser(name)
		return nil, err
	})
	return out, err
}

// SetUserDisabled disables or enables a user (op user.disable / user.enable).
func (c *Catalog) SetUserDisabled(ctx context.Context, a Actor, name string, disabled bool) (User, error) {
	op := "user.enable"
	if disabled {
		op = "user.disable"
	}
	var out User
	_, err := c.Change(ctx, a, op, name, func(t *Tx) (any, error) {
		var err error
		out, err = t.SetUserDisabled(name, disabled)
		return nil, err
	})
	return out, err
}

func keyDetail(k APIKey) map[string]any {
	d := map[string]any{"vaults": k.Vaults}
	if k.ExpiresAt != nil {
		d["expires_at"] = k.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return d
}

// AddKey adds an API key (op key.add, target user/key).
func (c *Catalog) AddKey(ctx context.Context, a Actor, in KeyInput) (APIKey, error) {
	var out APIKey
	_, err := c.Change(ctx, a, "key.add", in.User+"/"+in.Name, func(t *Tx) (any, error) {
		var err error
		out, err = t.AddKey(in)
		return keyDetail(out), err
	})
	return out, err
}

// BindKey binds a key to a vault (op key.bind, target user/key:vault).
func (c *Catalog) BindKey(ctx context.Context, a Actor, user, name, vault string) (APIKey, error) {
	var out APIKey
	_, err := c.Change(ctx, a, "key.bind", user+"/"+name+":"+vault, func(t *Tx) (any, error) {
		var err error
		out, err = t.BindKey(user, name, vault)
		return keyDetail(out), err
	})
	return out, err
}

// SetKeyWriteSpaces limits the spaces a key may write in a vault (op
// key.scope, target user/key:vault); nil lifts the limit.
func (c *Catalog) SetKeyWriteSpaces(ctx context.Context, a Actor, user, name, vault string, spaces *[]string) (APIKey, error) {
	var out APIKey
	_, err := c.Change(ctx, a, "key.scope", user+"/"+name+":"+vault, func(t *Tx) (any, error) {
		var err error
		out, err = t.SetKeyWriteSpaces(user, name, vault, spaces)
		d := map[string]any{"vault": vault, "write_spaces": nil}
		if ws, ok := out.WriteSpaces[vault]; ok {
			d["write_spaces"] = ws
		}
		return d, err
	})
	return out, err
}

// UnbindKey unbinds a key from a vault (op key.unbind).
func (c *Catalog) UnbindKey(ctx context.Context, a Actor, user, name, vault string) (APIKey, error) {
	var out APIKey
	_, err := c.Change(ctx, a, "key.unbind", user+"/"+name+":"+vault, func(t *Tx) (any, error) {
		var err error
		out, err = t.UnbindKey(user, name, vault)
		return keyDetail(out), err
	})
	return out, err
}

// RevokeKey deletes a key (op key.revoke).
func (c *Catalog) RevokeKey(ctx context.Context, a Actor, user, name string) (APIKey, error) {
	var out APIKey
	_, err := c.Change(ctx, a, "key.revoke", user+"/"+name, func(t *Tx) (any, error) {
		var err error
		out, err = t.RevokeKey(user, name)
		return keyDetail(out), err
	})
	return out, err
}

// PutAdminKey stores an admin key, replacing one of the same name (op
// admin-key.gen).
func (c *Catalog) PutAdminKey(ctx context.Context, a Actor, name, sha256hex string, expires time.Time) (replaced bool, err error) {
	_, err = c.Change(ctx, a, "admin-key.gen", name, func(t *Tx) (any, error) {
		var err error
		replaced, err = t.PutAdminKey(name, sha256hex, expires)
		return map[string]any{"expires_at": expires.UTC().Format(time.RFC3339), "replaced": replaced}, err
	})
	return replaced, err
}

// RevokeAdminKey deletes an admin key (op admin-key.revoke).
func (c *Catalog) RevokeAdminKey(ctx context.Context, a Actor, name string) error {
	_, err := c.Change(ctx, a, "admin-key.revoke", name, func(t *Tx) (any, error) {
		return nil, t.RevokeAdminKey(name)
	})
	return err
}

// AddAdminAccount creates an admin account (op admin-account.add).
func (c *Catalog) AddAdminAccount(ctx context.Context, a Actor, name, passwordBcrypt string, mustChange bool) error {
	_, err := c.Change(ctx, a, "admin-account.add", name, func(t *Tx) (any, error) {
		_, err := t.AddAdminAccount(name, passwordBcrypt, mustChange)
		return map[string]any{"must_change_password": mustChange}, err
	})
	return err
}

// PasswordChange is a new password for an admin account.
type PasswordChange struct {
	Name           string
	PasswordBcrypt string
	MustChange     bool
	// Check, when set, runs inside the transaction with the account's current
	// hash, so the old password is verified against what is committed; an
	// error refuses the change.
	Check func(currentBcrypt string) error
	// Create makes the account when it does not exist (the local reset).
	Create bool
}

// SetAdminPassword replaces an admin account's password hash (op is
// admin.passwd for the account itself, admin-password.reset for the local
// command). When the account is the initial admin, its password file is
// removed. It reports whether the account was created.
func (c *Catalog) SetAdminPassword(ctx context.Context, a Actor, op string, p PasswordChange) (created bool, err error) {
	initial := false
	_, err = c.Change(ctx, a, op, p.Name, func(t *Tx) (any, error) {
		cur, err := t.AdminAccount(p.Name)
		switch {
		case KindOf(err) == NotFound && p.Create:
			if _, err := t.AddAdminAccount(p.Name, p.PasswordBcrypt, p.MustChange); err != nil {
				return nil, err
			}
			created = true
		case err != nil:
			return nil, err
		default:
			if p.Check != nil {
				if err := p.Check(cur.PasswordBcrypt); err != nil {
					return nil, err
				}
			}
			if err := t.SetAdminPassword(p.Name, p.PasswordBcrypt, p.MustChange); err != nil {
				return nil, err
			}
		}
		v, err := t.meta(metaInitialAdmin)
		initial = v == p.Name
		return map[string]any{"must_change_password": p.MustChange, "created": created}, err
	})
	if err == nil && initial {
		c.removeInitialPassword()
	}
	return created, err
}

// AdminAccount returns an admin account as this transaction sees it.
func (t *Tx) AdminAccount(name string) (AdminAccount, error) {
	var a AdminAccount
	var ca, ua string
	err := t.tx.QueryRowContext(t.ctx, `SELECT name, password_bcrypt, must_change_password, created_at, updated_at FROM admin_accounts WHERE name = ?`, name).
		Scan(&a.Name, &a.PasswordBcrypt, &a.MustChangePassword, &ca, &ua)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminAccount{}, errf(NotFound, "no admin account %q", name)
	}
	if err != nil {
		return AdminAccount{}, fmt.Errorf("catalog: %w", err)
	}
	return a, parseTimes(&a.CreatedAt, ca, &a.UpdatedAt, ua)
}

// InitialAdminPasswordFile is the file, in the data directory, that holds the
// initial admin password until it is changed.
const InitialAdminPasswordFile = "initial-admin-password"

// metaInitialAdmin records the name of the initial admin account once it was
// created.
const metaInitialAdmin = "initial_admin"

// metaHadAdminCredential records that an admin key or account existed once.
// The initial admin account is only made for a catalog that never had one:
// an operator who revoked the last credential on purpose does not get an
// account back at the next start.
const metaHadAdminCredential = "had_admin_credential"

func (t *Tx) meta(key string) (string, error) {
	var v string
	err := t.tx.QueryRowContext(t.ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("catalog: %w", err)
	}
	return v, nil
}

func (t *Tx) setMeta(key, value string) error {
	_, err := t.exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, key, value)
	return err
}

// InitialAdminNeeded reports whether EnsureInitialAdmin would create an
// account: no admin credential now and never one before. It lets the caller
// skip hashing a password that would not be used.
func (c *Catalog) InitialAdminNeeded(ctx context.Context) (bool, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("catalog: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // read only
	t := &Tx{c: c, tx: tx, ctx: ctx}
	for _, k := range []string{metaInitialAdmin, metaHadAdminCredential} {
		if v, err := t.meta(k); err != nil || v != "" {
			return false, err
		}
	}
	has, err := t.HasAdminCredential()
	return !has, err
}

// InitialPasswordPath is where EnsureInitialAdmin writes the password.
func (c *Catalog) InitialPasswordPath() string {
	return filepath.Join(c.fileDir, InitialAdminPasswordFile)
}

func (c *Catalog) removeInitialPassword() {
	if err := os.Remove(c.InitialPasswordPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		c.log.Warn("could not remove the initial admin password file", "path", c.InitialPasswordPath(), "err", err.Error())
	}
}

// EnsureInitialAdmin creates the admin account name, which must change its
// password at first login, when the catalog has no admin key and no admin
// account and never had one (op admin-account.initial). The
// password (random, chosen by the caller, who also passes its bcrypt hash) is
// written to InitialPasswordPath (0600) before the account is committed and
// removed again if the commit fails, so a committed account always has its
// password on disk. It returns whether it created the account.
func (c *Catalog) EnsureInitialAdmin(ctx context.Context, name, password, passwordBcrypt string) (bool, error) {
	if password == "" || strings.ContainsAny(password, "\r\n") {
		return false, errf(Invalid, "invalid initial password")
	}
	wrote := false
	_, err := c.Change(ctx, Local, "admin-account.initial", name, func(t *Tx) (any, error) {
		for _, k := range []string{metaInitialAdmin, metaHadAdminCredential} {
			if v, err := t.meta(k); err != nil {
				return nil, err
			} else if v != "" {
				return nil, errNoChange
			}
		}
		has, err := t.HasAdminCredential()
		if err != nil {
			return nil, err
		}
		if has {
			return nil, errNoChange
		}
		if _, err := t.AddAdminAccount(name, passwordBcrypt, true); err != nil {
			return nil, err
		}
		if err := t.setMeta(metaInitialAdmin, name); err != nil {
			return nil, err
		}
		if err := writePrivate(c.InitialPasswordPath(), []byte(password+"\n")); err != nil {
			return nil, err
		}
		wrote = true
		return map[string]any{"must_change_password": true, "password_file": c.InitialPasswordPath()}, nil
	})
	if err != nil {
		// The file may come from a dry run whose change did not happen (an
		// error, or another process made an admin credential in between).
		if wrote {
			c.removeInitialPassword()
		}
		if errors.Is(err, errNoChange) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// writePrivate writes data to path (0600) through a temp file and a rename.
func writePrivate(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("catalog: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	return nil
}
