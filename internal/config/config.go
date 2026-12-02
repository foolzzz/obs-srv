// Package config loads obs-srv settings from environment variables and an
// optional YAML file (callers, spaces, allowed hosts).
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// DefaultVault is the name of the single vault of a config without "vaults".
const DefaultVault = "default"

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`) // users and keys
	hexRE  = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// Vault is one configured vault: a directory of notes with its own git
// repository, index and spaces.
type Vault struct {
	Name        string        `yaml:"name"`
	Description string        `yaml:"description,omitempty"`
	Dir         string        `yaml:"dir,omitempty"`    // default <OBS_DATA_DIR>/<name>
	Spaces      []space.Space `yaml:"spaces,omitempty"` // default: the top-level spaces
}

// Admin is one admin key: it authenticates on the admin listener only and
// has no access to any vault. Only its SHA-256 is stored. Expires is required.
type Admin struct {
	Name    string `yaml:"name"`
	SHA256  string `yaml:"sha256"`
	Expires string `yaml:"expires"` // YYYY-MM-DD (midnight UTC) or RFC 3339; at most MaxAdminLifetime ahead
}

// AdminAccount is an admin login: an account name and a bcrypt password hash.
// A session obtained with it authenticates on the admin listener only, like an
// admin key. MustChangePassword restricts its sessions to changing the
// password (the default account starts that way).
type AdminAccount struct {
	Name               string `yaml:"name"`
	PasswordBcrypt     string `yaml:"password_bcrypt"`
	MustChangePassword bool   `yaml:"must_change_password"`
}

// MaxAdminLifetime is how far ahead an admin key may expire.
const MaxAdminLifetime = 365 * 24 * time.Hour

// Key is one API key of a user. Only its SHA-256 is stored.
type Key struct {
	Name    string   `yaml:"name"`
	SHA256  string   `yaml:"sha256"`
	Vaults  []string `yaml:"vaults"`
	Expires string   `yaml:"expires,omitempty"` // YYYY-MM-DD (midnight UTC) or RFC 3339
}

// User owns keys; its name is the git author of what its keys write.
type User struct {
	Name     string `yaml:"name"`
	Disabled bool   `yaml:"disabled,omitempty"`
	Keys     []Key  `yaml:"keys"`
}

// Caller is one configured client: a name (git author) and its token hash.
type Caller struct {
	Name        string `yaml:"name"`
	TokenSHA256 string `yaml:"token_sha256"`
}

// Config is the full runtime configuration.
type Config struct {
	DataDir       string        `yaml:"-"`
	Listen        string        `yaml:"-"`
	ConfigFile    string        `yaml:"-"`
	ReadOnly      bool          `yaml:"-"`
	ScanInterval  time.Duration `yaml:"-"`
	ExternalQuiet time.Duration `yaml:"-"`
	// MetricsListen is where /metrics is served, apart from the API port
	// (OBS_METRICS_LISTEN). Empty means not served.
	MetricsListen string `yaml:"-"`

	// AdminListen is the address of the admin listener (OBS_ADMIN_LISTEN):
	// loopback only; "off" or empty disables it.
	AdminListen string `yaml:"-"`
	// ImportMaxBytes and ImportMaxFiles cap what one admin import may extract
	// (OBS_IMPORT_MAX_BYTES, OBS_IMPORT_MAX_FILES).
	ImportMaxBytes int64 `yaml:"-"`
	ImportMaxFiles int   `yaml:"-"`
	// AdminAllowPublished (OBS_ADMIN_ALLOW_PUBLISHED) lets AdminListen be a
	// non-loopback address, for a container whose admin port is published on
	// a host loopback address only. Without it only loopback is accepted.
	AdminAllowPublished bool `yaml:"-"`

	// ConfigHash is the SHA-256 (hex) of the config file this value was read from.
	ConfigHash string `yaml:"-"`

	Callers        []Caller       `yaml:"callers,omitempty"` // legacy: each is a user and key of the same name, bound to every vault
	Users          []User         `yaml:"users,omitempty"`
	Vaults         []Vault        `yaml:"vaults,omitempty"`         // empty = one vault "default" at OBS_DATA_DIR
	Admins         []Admin        `yaml:"admins,omitempty"`         // admin keys; only the local `obs-srv admin-key` command changes them
	AdminAccounts  []AdminAccount `yaml:"admin_accounts,omitempty"` // admin logins; changed by `obs-cli admin passwd` and `obs-srv admin-password`
	AllowedHosts   []string       `yaml:"allowed_hosts"`            // optional Host allow-list (host[:port] or host); empty = any Host
	AllowedOrigins []string       `yaml:"allowed_origins"`          // optional Origin allow-list; empty = any Origin
	Spaces         []space.Space  `yaml:"spaces"`                   // empty = space.Default()
	MaxReadBytes   int            `yaml:"max_read_bytes"`           // per read result; default 256 KiB
	ExternalAuthor string         `yaml:"external_author"`          // author for commits of out-of-band edits; default "external"
	Timezone       string         `yaml:"timezone"`                 // IANA name (e.g. "Asia/Shanghai") for "today" in daily notes and template dates; default: the process's local zone (OBS_TZ overrides)
}

// Defaults.
const (
	DefaultDataDir        = "/vault"
	DefaultListen         = "0.0.0.0:8080"
	DefaultImportMaxBytes = 2 << 30 // 2 GiB extracted
	DefaultImportMaxFiles = 200_000
	DefaultAdminListen    = "off" // listeners are opt in: a second instance or a busy port must not stop the server
	DefaultConfigFile     = "/etc/obs-srv/config.yaml"
	DefaultMetricsListen  = "off"
	DefaultScanInterval   = 2 * time.Second
	DefaultExternalQuiet  = 60 * time.Second
	DefaultMaxReadBytes   = 256 << 10
)

// Load reads env vars (OBS_DATA_DIR, or its former name OBS_VAULT_DIR,
// OBS_LISTEN, OBS_CONFIG, OBS_READONLY, OBS_SCAN_INTERVAL, OBS_EXTERNAL_QUIET)
// and the YAML file they point to.
func Load() (*Config, error) { return LoadFile(env("OBS_CONFIG", DefaultConfigFile)) }

// LoadFile is Load for the config file at path instead of OBS_CONFIG. It has
// no side effects: nothing is created, written or listened on, so it can
// validate a file before it is put in place (`obs-srv check-config`). Paths
// are judged as given, so check a file where it will live: a config file
// inside a vault directory is refused.
func LoadFile(path string) (*Config, error) {
	c := &Config{
		DataDir:       env("OBS_DATA_DIR", env("OBS_VAULT_DIR", DefaultDataDir)),
		Listen:        env("OBS_LISTEN", DefaultListen),
		AdminListen:   env("OBS_ADMIN_LISTEN", DefaultAdminListen),
		ConfigFile:    path,
		ScanInterval:  DefaultScanInterval,
		ExternalQuiet: DefaultExternalQuiet,
		MetricsListen: env("OBS_METRICS_LISTEN", DefaultMetricsListen),
	}
	if strings.EqualFold(c.MetricsListen, "off") {
		c.MetricsListen = ""
	}
	var err error
	if v := os.Getenv("OBS_READONLY"); v != "" {
		if c.ReadOnly, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("OBS_READONLY: %w", err)
		}
	}
	if c.ScanInterval, err = envDuration("OBS_SCAN_INTERVAL", DefaultScanInterval); err != nil {
		return nil, err
	}
	if c.ExternalQuiet, err = envDuration("OBS_EXTERNAL_QUIET", DefaultExternalQuiet); err != nil {
		return nil, err
	}
	if c.ImportMaxBytes, err = envInt64("OBS_IMPORT_MAX_BYTES", DefaultImportMaxBytes); err != nil {
		return nil, err
	}
	var maxFiles int64
	if maxFiles, err = envInt64("OBS_IMPORT_MAX_FILES", DefaultImportMaxFiles); err != nil {
		return nil, err
	}
	c.ImportMaxFiles = int(maxFiles)
	if v := os.Getenv("OBS_ADMIN_ALLOW_PUBLISHED"); v != "" {
		if c.AdminAllowPublished, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("OBS_ADMIN_ALLOW_PUBLISHED: %w", err)
		}
	}
	if err := ValidateAdminListen(c.AdminListen, c.AdminAllowPublished); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(c.ConfigFile)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", c.ConfigFile, err)
	}
	return c.parse(raw)
}

// ValidateAdminListen accepts "off", "" and host:port. Without allowPublished
// the host must be a loopback IP (127.0.0.0/8, ::1) or "localhost": the admin
// interface can change who may read the vault, so it does not listen on a
// routable address by default. With allowPublished (OBS_ADMIN_ALLOW_PUBLISHED)
// any host is accepted, for a container whose port is published on a host
// loopback address; the caller logs a warning.
func ValidateAdminListen(addr string, allowPublished bool) error {
	if addr == "" || addr == "off" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return fmt.Errorf("OBS_ADMIN_LISTEN %q: want host:port or off", addr)
	}
	if allowPublished {
		return nil
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("OBS_ADMIN_LISTEN %q: the admin interface listens on loopback only (127.0.0.0/8, ::1, localhost); set OBS_ADMIN_ALLOW_PUBLISHED=true only for a container whose port is published on a host loopback address", addr)
}

// Reload re-reads base.ConfigFile and returns a fully validated Config that
// keeps base's environment-derived settings. base is not modified.
func Reload(base *Config) (*Config, error) {
	raw, err := os.ReadFile(base.ConfigFile)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", base.ConfigFile, err)
	}
	return base.Parse(raw)
}

// Parse validates raw YAML on top of c's environment-derived settings and
// returns the result. c is not modified.
func (c *Config) Parse(raw []byte) (*Config, error) {
	n := &Config{
		DataDir: c.DataDir, Listen: c.Listen, AdminListen: c.AdminListen, AdminAllowPublished: c.AdminAllowPublished, ImportMaxBytes: c.ImportMaxBytes, ImportMaxFiles: c.ImportMaxFiles, ConfigFile: c.ConfigFile, ReadOnly: c.ReadOnly,
		ScanInterval: c.ScanInterval, ExternalQuiet: c.ExternalQuiet, MetricsListen: c.MetricsListen,
	}
	return n.parse(raw)
}

func (c *Config) parse(raw []byte) (*Config, error) {
	if err := yaml.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
	}
	if err := checkRenamedKeys(raw); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	c.ConfigHash = hex.EncodeToString(sum[:])
	return c, c.finish()
}

// checkRenamedKeys refuses a config written before the vault list was called
// vaults and the in-vault partitions spaces. Such a file has its vault list
// under spaces (entries with a name but no prefix), partitions under zones,
// or key bindings under spaces. Read with the current names, the vault list
// would turn into partitions and the zones would be ignored, so the file is
// refused instead of being served differently.
func checkRenamedKeys(raw []byte) error {
	var doc struct {
		Zones  any              `yaml:"zones"`
		Spaces []map[string]any `yaml:"spaces"`
		Vaults []struct {
			Name   string           `yaml:"name"`
			Zones  any              `yaml:"zones"`
			Spaces []map[string]any `yaml:"spaces"`
		} `yaml:"vaults"`
		Users []struct {
			Name string           `yaml:"name"`
			Keys []map[string]any `yaml:"keys"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil // not this shape; the typed decode and validation report it
	}
	spaces := func(where string, list []map[string]any) error {
		for i, e := range list {
			if _, ok := e["prefix"]; !ok {
				return fmt.Errorf("config: %s entry %d (name %v) has no prefix. The vault list is now `vaults:`; `spaces:` entries are in-vault partitions and need a prefix (\"\" for the root space)", where, i+1, e["name"])
			}
		}
		return nil
	}
	if doc.Zones != nil {
		return fmt.Errorf("config: `zones:` is now `spaces:` (the in-vault partitions); rename the key")
	}
	if err := spaces("spaces:", doc.Spaces); err != nil {
		return err
	}
	for _, v := range doc.Vaults {
		if v.Zones != nil {
			return fmt.Errorf("config: vault %q: `zones:` is now `spaces:` (the in-vault partitions); rename the key", v.Name)
		}
		if err := spaces(fmt.Sprintf("vault %q: spaces:", v.Name), v.Spaces); err != nil {
			return err
		}
	}
	for _, u := range doc.Users {
		for _, k := range u.Keys {
			if _, ok := k["spaces"]; ok {
				return fmt.Errorf("config: key %s/%v: the vaults a key is bound to are now listed under `vaults:`, not `spaces:`", u.Name, k["name"])
			}
		}
	}
	return nil
}

// Hash returns the hex SHA-256 of raw, the form stored in ConfigHash.
func Hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (c *Config) finish() error {
	if len(c.Callers)+len(c.Users) == 0 {
		return fmt.Errorf("config: at least one caller or user key is required")
	}
	if len(c.Spaces) == 0 {
		c.Spaces = space.Default()
	}
	if _, err := space.NewSet(c.Spaces); err != nil {
		return fmt.Errorf("config: spaces: %w", err)
	}
	if err := c.validateVaults(); err != nil {
		return err
	}
	if err := c.validateUsers(); err != nil {
		return err
	}
	if err := c.validateAdmins(time.Now()); err != nil {
		return err
	}
	if c.MaxReadBytes <= 0 {
		c.MaxReadBytes = DefaultMaxReadBytes
	}
	if tz := os.Getenv("OBS_TZ"); tz != "" {
		c.Timezone = tz
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return fmt.Errorf("config: timezone %q: %w", c.Timezone, err)
		}
	}
	if c.ExternalAuthor == "" {
		c.ExternalAuthor = "external"
	}
	if c.ScanInterval <= 0 || c.ExternalQuiet <= 0 {
		return fmt.Errorf("config: scan interval and external quiet period must be positive")
	}
	return nil
}

func (c *Config) validateVaults() error {
	seen := map[string]bool{}
	dirs := map[string]string{}
	for _, sp := range c.VaultSpecs() {
		if !api.ValidVaultName(sp.Name) {
			return fmt.Errorf("config: invalid vault name %q (want %s)", sp.Name, "^[a-z0-9][a-z0-9-]{0,31}$")
		}
		if seen[sp.Name] {
			return fmt.Errorf("config: duplicate vault %q", sp.Name)
		}
		seen[sp.Name] = true
		if _, err := space.NewSet(sp.Spaces); err != nil {
			return fmt.Errorf("config: vault %q spaces: %w", sp.Name, err)
		}
		if c.ConfigFile != "" && DirsOverlap(sp.Dir, c.ConfigFile) {
			return fmt.Errorf("config: the config file %s lies inside vault %q (%s); it holds key hashes and would be committed with the notes. Keep it in its own directory", c.ConfigFile, sp.Name, sp.Dir)
		}
		for other, od := range dirs {
			if DirsOverlap(sp.Dir, od) {
				return fmt.Errorf("config: vaults %q and %q have equal or nested directories", other, sp.Name)
			}
		}
		dirs[sp.Name] = sp.Dir
	}
	return nil
}

// ResolveDir returns dir as an absolute path with symlinks resolved. For a
// directory that does not exist yet, the deepest existing parent is resolved
// and the missing rest appended.
func ResolveDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	rest := ""
	for p := abs; ; {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return abs
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// DirsOverlap reports whether a and b, as resolved by ResolveDir, are the same
// directory or one contains the other.
func DirsOverlap(a, b string) bool {
	a, b = ResolveDir(a), ResolveDir(b)
	within := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}

// ValidName reports whether s is a well-formed user or key name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

func (c *Config) validateAdmins(now time.Time) error {
	userHashes := map[string]bool{}
	for _, k := range c.KeySpecs() {
		userHashes[k.SHA256] = true
	}
	names := map[string]bool{}
	hashes := map[string]bool{}
	for _, a := range c.Admins {
		if !nameRE.MatchString(a.Name) {
			return fmt.Errorf("config: invalid admin key name %q (want %s)", a.Name, nameRE)
		}
		if names[a.Name] {
			return fmt.Errorf("config: duplicate admin key %q", a.Name)
		}
		names[a.Name] = true
		if !hexRE.MatchString(a.SHA256) {
			return fmt.Errorf("config: admin key %s needs a 64-hex sha256", a.Name)
		}
		h := strings.ToLower(a.SHA256)
		if hashes[h] || userHashes[h] {
			return fmt.Errorf("config: admin key %s has the same sha256 as another key", a.Name)
		}
		hashes[h] = true
		exp, err := ParseExpires(a.Expires)
		if err != nil {
			return fmt.Errorf("config: admin key %s: %w", a.Name, err)
		}
		if exp == nil {
			return fmt.Errorf("config: admin key %s needs an expires value", a.Name)
		}
		if exp.After(now.Add(MaxAdminLifetime)) {
			return fmt.Errorf("config: admin key %s expires more than 365 days ahead", a.Name)
		}
	}
	accounts := map[string]bool{}
	for _, a := range c.AdminAccounts {
		if !nameRE.MatchString(a.Name) {
			return fmt.Errorf("config: invalid admin account name %q (want %s)", a.Name, nameRE)
		}
		if accounts[a.Name] {
			return fmt.Errorf("config: duplicate admin account %q", a.Name)
		}
		accounts[a.Name] = true
		if _, err := bcrypt.Cost([]byte(a.PasswordBcrypt)); err != nil {
			return fmt.Errorf("config: admin account %s: password_bcrypt is not a bcrypt hash", a.Name)
		}
	}
	return nil
}

func (c *Config) validateUsers() error {
	names := map[string]bool{}
	hashes := map[string]string{}
	vaults := map[string]bool{}
	for _, sp := range c.VaultSpecs() {
		vaults[sp.Name] = true
	}
	addHash := func(owner, h string) error {
		if !hexRE.MatchString(h) {
			return fmt.Errorf("config: %s needs a 64-hex sha256", owner)
		}
		h = strings.ToLower(h)
		if prev, dup := hashes[h]; dup {
			return fmt.Errorf("config: %s and %s have the same sha256", prev, owner)
		}
		hashes[h] = owner
		return nil
	}
	if len(c.Callers) > 0 && !vaults[DefaultVault] {
		return fmt.Errorf("config: callers are bound to the vault %q, which is not configured; add it to vaults or move the callers to users", DefaultVault)
	}
	for _, cl := range c.Callers {
		if cl.Name == "" { // legacy callers keep their historical, looser name rule
			return fmt.Errorf("config: caller needs a name")
		}
		if names[cl.Name] {
			return fmt.Errorf("config: duplicate caller or user %q", cl.Name)
		}
		names[cl.Name] = true
		if err := addHash("caller "+cl.Name, cl.TokenSHA256); err != nil {
			return err
		}
	}
	for _, u := range c.Users {
		if !nameRE.MatchString(u.Name) {
			return fmt.Errorf("config: invalid user name %q (want %s)", u.Name, nameRE)
		}
		if names[u.Name] {
			return fmt.Errorf("config: duplicate caller or user %q", u.Name)
		}
		names[u.Name] = true
		keys := map[string]bool{}
		for _, k := range u.Keys {
			owner := "key " + u.Name + "/" + k.Name
			if !nameRE.MatchString(k.Name) {
				return fmt.Errorf("config: user %q: invalid key name %q (want %s)", u.Name, k.Name, nameRE)
			}
			if keys[k.Name] {
				return fmt.Errorf("config: user %q: duplicate key %q", u.Name, k.Name)
			}
			keys[k.Name] = true
			if err := addHash(owner, k.SHA256); err != nil {
				return err
			}
			if len(k.Vaults) == 0 {
				return fmt.Errorf("config: %s is bound to no vault", owner)
			}
			bound := map[string]bool{}
			for _, sn := range k.Vaults {
				if !vaults[sn] {
					return fmt.Errorf("config: %s is bound to unknown vault %q", owner, sn)
				}
				if bound[sn] {
					return fmt.Errorf("config: %s binds vault %q twice", owner, sn)
				}
				bound[sn] = true
			}
			if _, err := ParseExpires(k.Expires); err != nil {
				return fmt.Errorf("config: %s: %w", owner, err)
			}
		}
	}
	return nil
}

// ParseExpires parses a key's expires value: empty means never (nil),
// YYYY-MM-DD is midnight UTC at the start of that day, otherwise RFC 3339.
func ParseExpires(s string) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return &t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, fmt.Errorf("invalid expires %q (want YYYY-MM-DD or RFC 3339)", s)
	}
	t = t.UTC()
	return &t, nil
}

// VaultSpec is a resolved vault.
type VaultSpec struct {
	Name, Description, Dir string
	Spaces                 []space.Space
}

// VaultSpecs returns the configured vaults with defaults applied: no "vaults"
// yields the single vault "default" at DataDir; otherwise dir defaults to
// <DataDir>/<name> and spaces to the top-level spaces. Sorted by name.
func (c *Config) VaultSpecs() []VaultSpec {
	top := c.Spaces
	if len(top) == 0 {
		top = space.Default()
	}
	if len(c.Vaults) == 0 {
		return []VaultSpec{{Name: DefaultVault, Dir: c.DataDir, Spaces: top}}
	}
	out := make([]VaultSpec, 0, len(c.Vaults))
	for _, sp := range c.Vaults {
		s := VaultSpec(sp)
		if s.Dir == "" {
			s.Dir = filepath.Join(c.DataDir, sp.Name)
		}
		if len(s.Spaces) == 0 {
			s.Spaces = top
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// KeySpec is a resolved API key.
type KeySpec struct {
	User, Key, SHA256 string
	Vaults            []string // sorted
	Expires           *time.Time
	Disabled          bool
}

// KeySpecs returns every key: those of users, plus one per legacy caller
// (user and key of the same name, bound to the vault "default" only). Call it on a
// validated config.
func (c *Config) KeySpecs() []KeySpec {
	var out []KeySpec
	for _, cl := range c.Callers {
		out = append(out, KeySpec{User: cl.Name, Key: cl.Name, SHA256: strings.ToLower(cl.TokenSHA256), Vaults: []string{DefaultVault}})
	}
	for _, u := range c.Users {
		for _, k := range u.Keys {
			exp, _ := ParseExpires(k.Expires)
			sp := append([]string(nil), k.Vaults...)
			sort.Strings(sp)
			out = append(out, KeySpec{User: u.Name, Key: k.Name, SHA256: strings.ToLower(k.SHA256), Vaults: sp, Expires: exp, Disabled: u.Disabled})
		}
	}
	return out
}

// CallerHashes returns name -> token hash.
func (c *Config) CallerHashes() map[string]string {
	m := make(map[string]string, len(c.Callers))
	for _, cl := range c.Callers {
		m[cl.Name] = cl.TokenSHA256
	}
	return m
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt64(k string, def int64) (int64, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s: want a positive integer, got %q", k, v)
	}
	return n, nil
}

func envDuration(k string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", k, err)
	}
	return d, nil
}
