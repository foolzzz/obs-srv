package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Seed is a parsed seed file: the YAML configuration of earlier obs-srv
// versions. It is imported once, into an empty catalog.
type Seed struct {
	doc  seedDoc
	raw  []byte
	path string
}

// seedDoc is every key the YAML configuration had (with the names it had
// last: vaults, spaces, keys bound under vaults). Unknown keys are an error,
// so nothing in a seed is silently dropped.
type seedDoc struct {
	Callers []struct {
		Name        string `yaml:"name"`
		TokenSHA256 string `yaml:"token_sha256"`
	} `yaml:"callers"`
	Users []struct {
		Name     string `yaml:"name"`
		Disabled bool   `yaml:"disabled"`
		Keys     []struct {
			Name    string   `yaml:"name"`
			SHA256  string   `yaml:"sha256"`
			Vaults  []string `yaml:"vaults"`
			Expires string   `yaml:"expires"`
		} `yaml:"keys"`
	} `yaml:"users"`
	Vaults []struct {
		Name        string       `yaml:"name"`
		Description string       `yaml:"description"`
		Dir         string       `yaml:"dir"`
		Spaces      *[]seedSpace `yaml:"spaces"` // nil: the top-level spaces; empty: none
	} `yaml:"vaults"`
	Spaces *[]seedSpace `yaml:"spaces"` // of every vault that lists none; nil: the legacy four; empty: none
	Admins []struct {
		Name    string `yaml:"name"`
		SHA256  string `yaml:"sha256"`
		Expires string `yaml:"expires"`
	} `yaml:"admins"`
	AdminAccounts []struct {
		Name               string `yaml:"name"`
		PasswordBcrypt     string `yaml:"password_bcrypt"`
		MustChangePassword bool   `yaml:"must_change_password"`
	} `yaml:"admin_accounts"`

	// Process settings: environment variables now, never imported.
	AllowedHosts   []string `yaml:"allowed_hosts"`
	AllowedOrigins []string `yaml:"allowed_origins"`
	MaxReadBytes   int      `yaml:"max_read_bytes"`
	ExternalAuthor string   `yaml:"external_author"`
	Timezone       string   `yaml:"timezone"`
}

// seedSpace is a space as the YAML configuration wrote it.
type seedSpace struct {
	Name           string   `yaml:"name"`
	Prefix         string   `yaml:"prefix"`
	Git            bool     `yaml:"git"`
	Write          string   `yaml:"write"`
	Flag           string   `yaml:"flag"`
	Registered     []string `yaml:"registered"`
	SearchDefault  bool     `yaml:"search_default"`
	Untrusted      bool     `yaml:"untrusted"`
	Description    string   `yaml:"description"`
	CommitPrefix   string   `yaml:"commit_prefix"`
	RequiredFields []string `yaml:"required_fields"`
	StaleDays      int      `yaml:"stale_days"`
}

func (z seedSpace) space() Space {
	return Space{
		Name: z.Name, Prefix: z.Prefix, Write: WritePolicy(z.Write), Flag: z.Flag, Registered: z.Registered,
		Git: z.Git, SearchDefault: z.SearchDefault, Untrusted: z.Untrusted, Description: z.Description,
		CommitPrefix: z.CommitPrefix, RequiredFields: z.RequiredFields, StaleDays: z.StaleDays,
	}
}

// LegacyDefaultSpaces is the space layout a vault had in earlier versions
// when the configuration named no spaces: an authoritative knowledge area, a
// personal area writable only with a flag, an untrusted import inbox and a
// generated area writable only under registered directories. A seed gives it
// to every vault that does not list its own, so upgrades keep their rules; a
// vault created later starts with no spaces.
func LegacyDefaultSpaces() []Space {
	return []Space{
		{Name: "codex-mem", Prefix: "codex-mem/", Git: true, Write: WriteAllow, SearchDefault: true, RequiredFields: []string{"kind", "summary"}},
		{Name: "mine", Prefix: "mine/", Git: true, Write: WriteFlag, Flag: "allow_mine", SearchDefault: true},
		{Name: "inbox", Prefix: "inbox/", Git: false, Write: WriteAllow, Untrusted: true, StaleDays: 30},
		{Name: "generated", Prefix: "generated/", Git: false, Write: WriteRegistered},
	}
}

// LegacyDefaultVault is the vault of a configuration without "vaults" (its
// one vault, which earlier versions kept at the data directory itself) and the
// vault every legacy caller is bound to. A seed puts it in
// <data dir>/vaults/default like any other vault.
const LegacyDefaultVault = "default"

// maxSeedBytes caps a seed file.
const maxSeedBytes = 4 << 20

// ReadSeed reads and parses the seed file at path.
func ReadSeed(path string) (*Seed, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSeedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read seed %s: %w", path, err)
	}
	if len(raw) > maxSeedBytes {
		return nil, fmt.Errorf("seed %s is larger than %d bytes", path, maxSeedBytes)
	}
	return ParseSeed(path, raw)
}

// ParseSeed parses raw as the seed file at path (path is only reported).
func ParseSeed(path string, raw []byte) (*Seed, error) {
	s := &Seed{raw: raw, path: path}
	if err := checkOldNames(raw); err != nil {
		return nil, fmt.Errorf("seed %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&s.doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("seed %s: %w", path, err)
	}
	return s, nil
}

// checkOldNames refuses a file written before the vault list was called
// vaults and the in-vault partitions spaces: read with the current names it
// would mean something else (the vault list would become partitions).
func checkOldNames(raw []byte) error {
	var doc struct {
		Zones  any              `yaml:"zones"`
		Spaces []map[string]any `yaml:"spaces"`
		Vaults []struct {
			Name  string `yaml:"name"`
			Zones any    `yaml:"zones"`
		} `yaml:"vaults"`
		Users []struct {
			Name string           `yaml:"name"`
			Keys []map[string]any `yaml:"keys"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil // not this shape; the strict decode reports it
	}
	if doc.Zones != nil {
		return errf(Invalid, "`zones:` is now `spaces:` (the partitions inside a vault); rename the key")
	}
	for i, e := range doc.Spaces {
		if _, ok := e["prefix"]; !ok {
			return errf(Invalid, "spaces: entry %d (name %v) has no prefix. The vault list is now `vaults:`; `spaces:` entries are partitions inside a vault and need a prefix (\"\" for the root space)", i+1, e["name"])
		}
	}
	for _, v := range doc.Vaults {
		if v.Zones != nil {
			return errf(Invalid, "vault %q: `zones:` is now `spaces:` (the partitions inside a vault); rename the key", v.Name)
		}
	}
	for _, u := range doc.Users {
		for _, k := range u.Keys {
			if _, ok := k["spaces"]; ok {
				return errf(Invalid, "key %s/%v: the vaults a key is bound to are now listed under `vaults:`, not `spaces:`", u.Name, k["name"])
			}
		}
	}
	return nil
}

// SHA256 is the hex SHA-256 of the seed file's content.
func (s *Seed) SHA256() string {
	sum := sha256.Sum256(s.raw)
	return hex.EncodeToString(sum[:])
}

// Path is where the seed was read from.
func (s *Seed) Path() string { return s.path }

// SeedSetting is a process setting found in a seed. It is not imported: it is
// an environment variable now.
type SeedSetting struct {
	Key   string // the YAML key
	Env   string // the environment variable that replaces it
	Value string
}

// Settings returns the process settings the seed sets, in key order.
func (s *Seed) Settings() []SeedSetting {
	var out []SeedSetting
	d := s.doc
	if len(d.AllowedHosts) > 0 {
		out = append(out, SeedSetting{"allowed_hosts", "OBS_ALLOWED_HOSTS", strings.Join(d.AllowedHosts, ",")})
	}
	if len(d.AllowedOrigins) > 0 {
		out = append(out, SeedSetting{"allowed_origins", "OBS_ALLOWED_ORIGINS", strings.Join(d.AllowedOrigins, ",")})
	}
	if d.ExternalAuthor != "" {
		out = append(out, SeedSetting{"external_author", "OBS_EXTERNAL_AUTHOR", d.ExternalAuthor})
	}
	if d.MaxReadBytes != 0 {
		out = append(out, SeedSetting{"max_read_bytes", "OBS_MAX_READ_BYTES", fmt.Sprint(d.MaxReadBytes)})
	}
	if d.Timezone != "" {
		out = append(out, SeedSetting{"timezone", "OBS_TZ", d.Timezone})
	}
	return out
}

// SeedResult says what a seed import wrote.
type SeedResult struct {
	Path          string `json:"path"`
	SHA256        string `json:"sha256"`
	Vaults        int    `json:"vaults"`
	Spaces        int    `json:"spaces"`
	Users         int    `json:"users"`
	Keys          int    `json:"keys"`
	AdminKeys     int    `json:"admin_keys"`
	AdminAccounts int    `json:"admin_accounts"`
	History       int    `json:"history"`
}

// Meta keys written by a seed import.
const (
	metaSeedSHA256 = "seed_sha256"
	metaSeedPath   = "seed_path"
	metaSeededAt   = "seeded_at"
)

// ErrNotEmpty means a seed was not imported because the catalog is not new:
// it holds data, or it was seeded or used before (its audit log is not
// empty), even if everything was removed since.
var ErrNotEmpty = errors.New("catalog: not empty")

// Seedable reports whether the catalog is new: empty, never seeded and with
// an empty audit log. Only a new catalog takes a seed; a catalog an operator
// emptied (removed the vaults, revoked a leaked admin key) never gets the
// seed's content back.
func (c *Catalog) Seedable(ctx context.Context) (bool, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("catalog: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // read only
	return (&Tx{c: c, tx: tx, ctx: ctx}).seedable()
}

func (t *Tx) seedable() (bool, error) {
	empty, err := t.Empty()
	if err != nil || !empty {
		return false, err
	}
	n, err := t.count(`SELECT (SELECT count(*) FROM audit) + (SELECT count(*) FROM meta WHERE key = ?)`, metaSeedSHA256)
	return n == 0, err
}

// Import imports s into the catalog in one transaction, if the catalog is
// new (see Seedable); otherwise it returns ErrNotEmpty and changes nothing. history rows
// (the audit of an earlier version, oldest first) are written before the
// "seed" row. Every object goes through the same checks as the admin
// operations; if one fails, nothing is imported.
func (c *Catalog) Import(ctx context.Context, s *Seed, history []AuditEntry) (SeedResult, error) {
	res := SeedResult{Path: s.path, SHA256: s.SHA256()}
	_, err := c.Change(ctx, Actor{Name: SeedActor, Source: LocalActor}, "seed", s.path, func(t *Tx) (any, error) {
		res = SeedResult{Path: s.path, SHA256: s.SHA256()} // fn may run more than once (see Change)
		ok, err := t.seedable()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotEmpty
		}
		t.loose = true
		defer func() { t.loose = false }()
		if err := s.importInto(t, &res); err != nil {
			return nil, fmt.Errorf("seed %s: %w", s.path, err)
		}
		for _, h := range history {
			if h.Time.IsZero() || h.Actor == "" || h.Op == "" {
				continue
			}
			detail := h.Detail
			if detail == "" {
				detail = "{}"
			}
			if err := insertAudit(t.ctx, t.tx, h, rawJSON(detail)); err != nil {
				return nil, err
			}
			res.History++
		}
		for k, v := range map[string]string{metaSeedSHA256: res.SHA256, metaSeedPath: s.path, metaSeededAt: t.ts()} {
			if _, err := t.exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, k, v); err != nil {
				return nil, err
			}
		}
		return res, nil
	})
	if errors.Is(err, ErrNotEmpty) {
		return SeedResult{}, ErrNotEmpty
	}
	if err != nil {
		return SeedResult{}, err
	}
	return res, nil
}

type rawJSON string

func (r rawJSON) MarshalJSON() ([]byte, error) { return []byte(r), nil }

func (s *Seed) importInto(t *Tx, res *SeedResult) error {
	d := s.doc
	// No spaces key at all means what it meant in earlier versions: the
	// four built-in spaces. An explicit empty list means none.
	top := LegacyDefaultSpaces()
	if d.Spaces != nil {
		top = make([]Space, 0, len(*d.Spaces))
		for _, z := range *d.Spaces {
			top = append(top, z.space())
		}
	}
	type vaultDef struct {
		in     VaultInput
		spaces []Space
	}
	var vaults []vaultDef
	if len(d.Vaults) == 0 {
		vaults = append(vaults, vaultDef{in: VaultInput{Name: LegacyDefaultVault}, spaces: top})
	}
	for _, sp := range d.Vaults {
		def := vaultDef{in: VaultInput{Name: sp.Name, Description: sp.Description, Dir: sp.Dir}, spaces: top}
		if sp.Spaces != nil {
			def.spaces = make([]Space, 0, len(*sp.Spaces))
			for _, z := range *sp.Spaces {
				def.spaces = append(def.spaces, z.space())
			}
		}
		vaults = append(vaults, def)
	}
	for _, v := range vaults {
		added, err := t.AddVault(v.in)
		if err != nil {
			return err
		}
		if s.path != "" && DirsOverlap(added.Dir, s.path) {
			return errf(Invalid, "the seed file %s lies inside vault %q (%s); it holds key hashes and would be committed with the notes. Keep it outside every vault", s.path, added.Name, added.Dir)
		}
		res.Vaults++
		for _, sp := range v.spaces {
			if _, err := t.AddSpace(v.in.Name, sp); err != nil {
				return fmt.Errorf("vault %q: %w", v.in.Name, err)
			}
			res.Spaces++
		}
	}
	for _, cl := range d.Callers {
		if _, err := t.AddUser(cl.Name); err != nil {
			return fmt.Errorf("caller %q: %w", cl.Name, err)
		}
		res.Users++
		if _, err := t.vaultID(LegacyDefaultVault); KindOf(err) == NotFound {
			return errf(Invalid, "callers are bound to the vault %q, which the seed does not define; add it to vaults or move the callers to users", LegacyDefaultVault)
		} else if err != nil {
			return err
		}
		if _, err := t.AddKey(KeyInput{User: cl.Name, Name: cl.Name, SHA256: cl.TokenSHA256, Vaults: []string{LegacyDefaultVault}}); err != nil {
			return fmt.Errorf("caller %q: %w", cl.Name, err)
		}
		res.Keys++
	}
	for _, u := range d.Users {
		if _, err := t.AddUser(u.Name); err != nil {
			return err
		}
		res.Users++
		for _, k := range u.Keys {
			exp, err := ParseExpires(k.Expires)
			if err != nil {
				return fmt.Errorf("key %s/%s: %w", u.Name, k.Name, err)
			}
			if _, err := t.AddKey(KeyInput{User: u.Name, Name: k.Name, SHA256: k.SHA256, Vaults: k.Vaults, ExpiresAt: exp}); err != nil {
				return err
			}
			res.Keys++
		}
		if u.Disabled {
			if _, err := t.SetUserDisabled(u.Name, true); err != nil {
				return err
			}
		}
	}
	for _, a := range d.Admins {
		exp, err := ParseExpires(a.Expires)
		if err != nil {
			return fmt.Errorf("admin key %s: %w", a.Name, err)
		}
		if exp == nil {
			return errf(Invalid, "admin key %s needs an expires value", a.Name)
		}
		names, err := t.strings(`SELECT name FROM admin_keys WHERE name = ?`, a.Name)
		if err != nil {
			return err
		}
		if len(names) > 0 {
			return errf(Invalid, "duplicate admin key %q", a.Name)
		}
		if _, err := t.PutAdminKey(a.Name, a.SHA256, *exp); err != nil {
			return err
		}
		res.AdminKeys++
	}
	for _, a := range d.AdminAccounts {
		if _, err := t.AddAdminAccount(a.Name, a.PasswordBcrypt, a.MustChangePassword); err != nil {
			return err
		}
		res.AdminAccounts++
	}
	return nil
}

// SeedSHA256 returns the SHA-256 and path of the seed that was imported, or
// empty strings when none was.
func (c *Catalog) SeedSHA256(ctx context.Context) (sum, path string, err error) {
	rows, err := c.db.QueryContext(ctx, `SELECT key, value FROM meta WHERE key IN (?, ?)`, metaSeedSHA256, metaSeedPath)
	if err != nil {
		return "", "", fmt.Errorf("catalog: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return "", "", fmt.Errorf("catalog: %w", err)
		}
		if k == metaSeedSHA256 {
			sum = v
		} else {
			path = v
		}
	}
	return sum, path, rows.Err()
}

// FindSeed returns the first candidate that exists, or "" when none does.
// A candidate that exists but cannot be read is an error.
func FindSeed(candidates []string) (string, error) {
	for _, p := range candidates {
		st, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("seed %s: %w", p, err)
		}
		if st.IsDir() {
			return "", fmt.Errorf("seed %s is a directory", p)
		}
		return p, nil
	}
	return "", nil
}

// CheckSeed validates the seed file at path without touching any catalog: it
// imports the seed into a scratch catalog that is removed afterwards. Vault
// directories are judged against dataDir as the server would, and each must be
// creatable (or a writable directory) for the current user.
func CheckSeed(ctx context.Context, path, dataDir string) (SeedResult, *Seed, error) {
	s, err := ReadSeed(path)
	if err != nil {
		return SeedResult{}, nil, err
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		s.path = abs
	}
	scratch, err := os.MkdirTemp("", "obs-srv-seed-check-*")
	if err != nil {
		return SeedResult{}, nil, err
	}
	defer os.RemoveAll(scratch)
	c, err := Open(ctx, Options{DataDir: dataDir, fileDir: scratch, Now: time.Now})
	if err != nil {
		return SeedResult{}, nil, err
	}
	defer c.Close()
	c.log = discardLogger
	res, err := c.Import(ctx, s, nil)
	if err != nil {
		return res, s, err
	}
	// The server would create each vault directory: make sure it can.
	snap, err := c.Load(ctx)
	if err != nil {
		return res, s, err
	}
	for _, v := range snap.Vaults {
		if err := checkCreatable(v.Dir); err != nil {
			return res, s, fmt.Errorf("vault %q: %w", v.Name, err)
		}
	}
	return res, s, nil
}
