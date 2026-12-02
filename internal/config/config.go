// Package config loads obs-srv's process settings from environment
// variables. What the server serves (vaults, spaces, users, keys, admin
// credentials) lives in the catalog (internal/catalog); a YAML file is only
// read once, as the seed of an empty catalog.
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the process configuration. It never changes while the server runs.
type Config struct {
	// DataDir holds the catalog (<DataDir>/obs-srv.db) and, by default, the
	// vaults (<DataDir>/vaults/<name>). OBS_DATA_DIR, or its former name
	// OBS_VAULT_DIR.
	DataDir string
	Listen  string // OBS_LISTEN
	// AdminListen is the address of the admin listener (OBS_ADMIN_LISTEN):
	// loopback only; "off" or empty disables it.
	AdminListen string
	// AdminAllowPublished (OBS_ADMIN_ALLOW_PUBLISHED) lets AdminListen be a
	// non-loopback address, for a container whose admin port is published on
	// a host loopback address only. Without it only loopback is accepted.
	AdminAllowPublished bool
	// MetricsListen is where /metrics is served, apart from the API port
	// (OBS_METRICS_LISTEN). Empty means not served.
	MetricsListen string
	ReadOnly      bool          // OBS_READONLY
	ScanInterval  time.Duration // OBS_SCAN_INTERVAL
	ExternalQuiet time.Duration // OBS_EXTERNAL_QUIET
	// ImportMaxBytes and ImportMaxFiles cap what one admin import may extract
	// (OBS_IMPORT_MAX_BYTES, OBS_IMPORT_MAX_FILES).
	ImportMaxBytes int64
	ImportMaxFiles int

	// Seed is the YAML file imported into an empty catalog: OBS_SEED, else
	// OBS_CONFIG, else DefaultSeedFile. Empty means no seed. Only an existing
	// file is imported.
	Seed string

	AllowedHosts   []string // OBS_ALLOWED_HOSTS: optional Host allow-list (host[:port] or host); empty = any Host
	AllowedOrigins []string // OBS_ALLOWED_ORIGINS: optional Origin allow-list; empty = any Origin
	MaxReadBytes   int      // OBS_MAX_READ_BYTES: per read result
	ExternalAuthor string   // OBS_EXTERNAL_AUTHOR: author of commits of out-of-band edits
	Timezone       string   // OBS_TZ: IANA name for "today" in daily notes and template dates; empty = the process's local zone
}

// Defaults.
const (
	DefaultDataDir        = "/data"
	DefaultListen         = "0.0.0.0:8080"
	DefaultImportMaxBytes = 2 << 30 // 2 GiB extracted
	DefaultImportMaxFiles = 200_000
	DefaultAdminListen    = "off" // listeners are opt in: a second instance or a busy port must not stop the server
	DefaultSeedFile       = "/etc/obs-srv/config.yaml"
	DefaultMetricsListen  = "off"
	DefaultScanInterval   = 2 * time.Second
	DefaultExternalQuiet  = 60 * time.Second
	DefaultMaxReadBytes   = 256 << 10
	DefaultExternalAuthor = "external"
)

// Load reads the process settings from the environment.
func Load() (*Config, error) {
	c := &Config{
		DataDir:        env("OBS_DATA_DIR", env("OBS_VAULT_DIR", DefaultDataDir)),
		Listen:         env("OBS_LISTEN", DefaultListen),
		AdminListen:    env("OBS_ADMIN_LISTEN", DefaultAdminListen),
		MetricsListen:  env("OBS_METRICS_LISTEN", DefaultMetricsListen),
		Seed:           env("OBS_SEED", env("OBS_CONFIG", DefaultSeedFile)),
		AllowedHosts:   list(os.Getenv("OBS_ALLOWED_HOSTS")),
		AllowedOrigins: list(os.Getenv("OBS_ALLOWED_ORIGINS")),
		ExternalAuthor: env("OBS_EXTERNAL_AUTHOR", DefaultExternalAuthor),
		Timezone:       os.Getenv("OBS_TZ"),
	}
	if strings.EqualFold(c.MetricsListen, "off") {
		c.MetricsListen = ""
	}
	var err error
	if c.ReadOnly, err = envBool("OBS_READONLY"); err != nil {
		return nil, err
	}
	if c.AdminAllowPublished, err = envBool("OBS_ADMIN_ALLOW_PUBLISHED"); err != nil {
		return nil, err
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
	n, err := envInt64("OBS_IMPORT_MAX_FILES", DefaultImportMaxFiles)
	if err != nil {
		return nil, err
	}
	c.ImportMaxFiles = int(n)
	if n, err = envInt64("OBS_MAX_READ_BYTES", DefaultMaxReadBytes); err != nil {
		return nil, err
	}
	c.MaxReadBytes = int(n)
	return c, c.Validate()
}

// Validate checks the settings that Load cannot get wrong by construction,
// for a Config built in code (tests, embedders). It fills in defaults for
// zero values that have one.
func (c *Config) Validate() error {
	if c.DataDir == "" {
		return fmt.Errorf("OBS_DATA_DIR: empty")
	}
	if err := ValidateAdminListen(c.AdminListen, c.AdminAllowPublished); err != nil {
		return err
	}
	if c.ScanInterval <= 0 || c.ExternalQuiet <= 0 {
		return fmt.Errorf("OBS_SCAN_INTERVAL and OBS_EXTERNAL_QUIET must be positive")
	}
	if c.MaxReadBytes <= 0 {
		c.MaxReadBytes = DefaultMaxReadBytes
	}
	if c.ExternalAuthor == "" {
		c.ExternalAuthor = DefaultExternalAuthor
	}
	if c.ImportMaxBytes <= 0 {
		c.ImportMaxBytes = DefaultImportMaxBytes
	}
	if c.ImportMaxFiles <= 0 {
		c.ImportMaxFiles = DefaultImportMaxFiles
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return fmt.Errorf("OBS_TZ %q: %w", c.Timezone, err)
		}
	}
	return nil
}

// AdminEnabled reports whether the admin listener is configured.
func (c *Config) AdminEnabled() bool { return c.AdminListen != "" && c.AdminListen != "off" }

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

// SeedEnv maps the YAML keys of a seed that are process settings now to the
// environment variables that replace them.
var SeedEnv = map[string]string{
	"allowed_hosts":   "OBS_ALLOWED_HOSTS",
	"allowed_origins": "OBS_ALLOWED_ORIGINS",
	"external_author": "OBS_EXTERNAL_AUTHOR",
	"max_read_bytes":  "OBS_MAX_READ_BYTES",
	"timezone":        "OBS_TZ",
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// list splits a comma-separated value, dropping empty items.
func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func envBool(k string) (bool, error) {
	v := os.Getenv(k)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %w", k, err)
	}
	return b, nil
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
