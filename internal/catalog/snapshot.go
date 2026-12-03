package catalog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Snapshot is an immutable view of the whole catalog at one point in time.
// It holds key and password hashes: never log it. Treat every field as
// read-only; it is shared by every request.
type Snapshot struct {
	Vaults        []Vault        `json:"vaults"`         // sorted by name
	Users         []User         `json:"users"`          // sorted by name
	Keys          []APIKey       `json:"keys"`           // sorted by user, then name
	AdminKeys     []AdminKey     `json:"admin_keys"`     // sorted by name
	AdminAccounts []AdminAccount `json:"admin_accounts"` // sorted by name

	// Hash identifies the content: two snapshots with the same Hash are equal.
	Hash string `json:"-"`
}

// Vault returns the vault called name.
func (s *Snapshot) Vault(name string) (*Vault, bool) {
	i := sort.Search(len(s.Vaults), func(i int) bool { return s.Vaults[i].Name >= name })
	if i < len(s.Vaults) && s.Vaults[i].Name == name {
		return &s.Vaults[i], true
	}
	return nil, false
}

// User returns the user called name.
func (s *Snapshot) User(name string) (*User, bool) {
	i := sort.Search(len(s.Users), func(i int) bool { return s.Users[i].Name >= name })
	if i < len(s.Users) && s.Users[i].Name == name {
		return &s.Users[i], true
	}
	return nil, false
}

// Key returns the key name of user.
func (s *Snapshot) Key(user, name string) (*APIKey, bool) {
	for i := range s.Keys {
		if s.Keys[i].User == user && s.Keys[i].Name == name {
			return &s.Keys[i], true
		}
	}
	return nil, false
}

// AdminAccount returns the admin account called name.
func (s *Snapshot) AdminAccount(name string) (*AdminAccount, bool) {
	for i := range s.AdminAccounts {
		if s.AdminAccounts[i].Name == name {
			return &s.AdminAccounts[i], true
		}
	}
	return nil, false
}

// Empty reports whether the snapshot has nothing at all: no vault, no user, no
// key, no admin key and no admin account.
func (s *Snapshot) Empty() bool {
	return len(s.Vaults)+len(s.Users)+len(s.Keys)+len(s.AdminKeys)+len(s.AdminAccounts) == 0
}

// Snapshot returns the snapshot the server has applied last, or nil before
// the first Refresh. It is what requests are served from.
func (c *Catalog) Snapshot() *Snapshot { return c.cur.Load() }

// Load reads the current content of the catalog without applying it.
func (c *Catalog) Load(ctx context.Context) (*Snapshot, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("catalog: begin read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // read only
	return loadSnapshot(ctx, tx)
}

// loadSnapshot reads every table through q (one transaction, so the tables
// agree with each other).
func loadSnapshot(ctx context.Context, q querier) (*Snapshot, error) {
	s := &Snapshot{Vaults: []Vault{}, Users: []User{}, Keys: []APIKey{}, AdminKeys: []AdminKey{}, AdminAccounts: []AdminAccount{}}
	fail := func(what string, err error) (*Snapshot, error) {
		return nil, fmt.Errorf("catalog: load %s: %w", what, err)
	}
	vaultByID := map[int64]int{}
	err := scanRows(ctx, q, `SELECT id, name, description, dir, created_at, updated_at FROM vaults ORDER BY name`, func(r *sql.Rows) error {
		var id int64
		var v Vault
		var ca, ua string
		if err := r.Scan(&id, &v.Name, &v.Description, &v.Dir, &ca, &ua); err != nil {
			return err
		}
		if err := parseTimes(&v.CreatedAt, ca, &v.UpdatedAt, ua); err != nil {
			return err
		}
		v.Spaces = []Space{}
		vaultByID[id] = len(s.Vaults)
		s.Vaults = append(s.Vaults, v)
		return nil
	})
	if err != nil {
		return fail("vaults", err)
	}
	err = scanRows(ctx, q, `SELECT vault_id, name, prefix, write, flag, registered, git, search_default, untrusted,
		description, commit_prefix, required_fields, stale_days FROM spaces ORDER BY vault_id, name`, func(r *sql.Rows) error {
		var vid int64
		var sp Space
		var reg, req string
		if err := r.Scan(&vid, &sp.Name, &sp.Prefix, &sp.Write, &sp.Flag, &reg, &sp.Git, &sp.SearchDefault, &sp.Untrusted,
			&sp.Description, &sp.CommitPrefix, &req, &sp.StaleDays); err != nil {
			return err
		}
		if err := unmarshalList(reg, &sp.Registered); err != nil {
			return err
		}
		if err := unmarshalList(req, &sp.RequiredFields); err != nil {
			return err
		}
		i, ok := vaultByID[vid]
		if !ok {
			return fmt.Errorf("space %q of unknown vault %d", sp.Name, vid)
		}
		s.Vaults[i].Spaces = append(s.Vaults[i].Spaces, sp)
		return nil
	})
	if err != nil {
		return fail("spaces", err)
	}
	userIdx := map[string]int{}
	err = scanRows(ctx, q, `SELECT name, disabled, created_at, updated_at FROM users ORDER BY name`, func(r *sql.Rows) error {
		var u User
		var ca, ua string
		if err := r.Scan(&u.Name, &u.Disabled, &ca, &ua); err != nil {
			return err
		}
		if err := parseTimes(&u.CreatedAt, ca, &u.UpdatedAt, ua); err != nil {
			return err
		}
		userIdx[u.Name] = len(s.Users)
		s.Users = append(s.Users, u)
		return nil
	})
	if err != nil {
		return fail("users", err)
	}
	keyByID := map[int64]int{}
	err = scanRows(ctx, q, `SELECT k.id, u.name, k.name, k.sha256, k.expires_at, u.disabled, k.created_at
		FROM api_keys k JOIN users u ON u.id = k.user_id ORDER BY u.name, k.name`, func(r *sql.Rows) error {
		var id int64
		var k APIKey
		var exp sql.NullString
		var ca string
		if err := r.Scan(&id, &k.User, &k.Name, &k.SHA256, &exp, &k.UserDisabled, &ca); err != nil {
			return err
		}
		var err error
		if k.CreatedAt, err = parseTime(ca); err != nil {
			return err
		}
		if exp.Valid {
			t, err := parseTime(exp.String)
			if err != nil {
				return err
			}
			k.ExpiresAt = &t
		}
		k.Vaults = []string{}
		keyByID[id] = len(s.Keys)
		s.Keys = append(s.Keys, k)
		s.Users[userIdx[k.User]].Keys++
		return nil
	})
	if err != nil {
		return fail("keys", err)
	}
	err = scanRows(ctx, q, `SELECT kv.key_id, v.name, kv.write_spaces FROM key_vaults kv JOIN vaults v ON v.id = kv.vault_id ORDER BY v.name`, func(r *sql.Rows) error {
		var id int64
		var name string
		var ws sql.NullString
		if err := r.Scan(&id, &name, &ws); err != nil {
			return err
		}
		i, ok := keyByID[id]
		if !ok {
			return fmt.Errorf("binding of unknown key %d", id)
		}
		if ws.Valid {
			var spaces []string
			if err := json.Unmarshal([]byte(ws.String), &spaces); err != nil {
				return fmt.Errorf("bad write scope %q: %w", ws.String, err)
			}
			if spaces == nil {
				spaces = []string{}
			}
			if s.Keys[i].WriteSpaces == nil {
				s.Keys[i].WriteSpaces = map[string][]string{}
			}
			s.Keys[i].WriteSpaces[name] = spaces
		}
		s.Keys[i].Vaults = append(s.Keys[i].Vaults, name)
		return nil
	})
	if err != nil {
		return fail("key bindings", err)
	}
	err = scanRows(ctx, q, `SELECT name, sha256, expires_at, created_at FROM admin_keys ORDER BY name`, func(r *sql.Rows) error {
		var a AdminKey
		var exp, ca string
		if err := r.Scan(&a.Name, &a.SHA256, &exp, &ca); err != nil {
			return err
		}
		if err := parseTimes(&a.ExpiresAt, exp, &a.CreatedAt, ca); err != nil {
			return err
		}
		s.AdminKeys = append(s.AdminKeys, a)
		return nil
	})
	if err != nil {
		return fail("admin keys", err)
	}
	err = scanRows(ctx, q, `SELECT name, password_bcrypt, must_change_password, created_at, updated_at FROM admin_accounts ORDER BY name`, func(r *sql.Rows) error {
		var a AdminAccount
		var ca, ua string
		if err := r.Scan(&a.Name, &a.PasswordBcrypt, &a.MustChangePassword, &ca, &ua); err != nil {
			return err
		}
		if err := parseTimes(&a.CreatedAt, ca, &a.UpdatedAt, ua); err != nil {
			return err
		}
		s.AdminAccounts = append(s.AdminAccounts, a)
		return nil
	})
	if err != nil {
		return fail("admin accounts", err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return fail("hash", err)
	}
	sum := sha256.Sum256(raw)
	s.Hash = hex.EncodeToString(sum[:])
	return s, nil
}

func scanRows(ctx context.Context, q querier, query string, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func parseTimes(a *time.Time, as string, b *time.Time, bs string) error {
	var err error
	if *a, err = parseTime(as); err != nil {
		return err
	}
	*b, err = parseTime(bs)
	return err
}

func unmarshalList(raw string, dst *[]string) error {
	var v []string
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return fmt.Errorf("bad list %q: %w", raw, err)
	}
	if len(v) > 0 {
		*dst = v
	}
	return nil
}

func marshalList(v []string) string {
	if len(v) == 0 {
		return "[]"
	}
	raw, _ := json.Marshal(v) // a []string always encodes
	return string(raw)
}
