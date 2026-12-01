// Package config loads obs-srv settings from environment variables and an
// optional YAML file (callers, zones, allowed hosts).
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/internal/zone"
)

// Caller is one configured client: a name (git author) and its token hash.
type Caller struct {
	Name        string `yaml:"name"`
	TokenSHA256 string `yaml:"token_sha256"`
}

// Config is the full runtime configuration.
type Config struct {
	VaultDir      string        `yaml:"-"`
	Listen        string        `yaml:"-"`
	ConfigFile    string        `yaml:"-"`
	ReadOnly      bool          `yaml:"-"`
	ScanInterval  time.Duration `yaml:"-"`
	ExternalQuiet time.Duration `yaml:"-"`

	Callers        []Caller    `yaml:"callers"`
	AllowedHosts   []string    `yaml:"allowed_hosts"`   // Host header allow-list (host[:port] or host); empty = localhost names only
	AllowedOrigins []string    `yaml:"allowed_origins"` // Origin header allow-list; requests with other Origins are rejected
	Zones          []zone.Zone `yaml:"zones"`           // empty = zone.Default()
	MaxReadBytes   int         `yaml:"max_read_bytes"`  // per read result; default 256 KiB
	ExternalAuthor string      `yaml:"external_author"` // author for commits of out-of-band edits; default "external"
	Timezone       string      `yaml:"timezone"`        // IANA name (e.g. "Asia/Shanghai") for "today" in daily notes and template dates; default: the process's local zone (OBS_TZ overrides)
}

// Defaults.
const (
	DefaultVaultDir      = "/vault"
	DefaultListen        = "0.0.0.0:8080"
	DefaultConfigFile    = "/etc/obs-srv/config.yaml"
	DefaultScanInterval  = 2 * time.Second
	DefaultExternalQuiet = 60 * time.Second
	DefaultMaxReadBytes  = 256 << 10
)

// Load reads env vars (OBS_VAULT_DIR, OBS_LISTEN, OBS_CONFIG, OBS_READONLY,
// OBS_SCAN_INTERVAL, OBS_EXTERNAL_QUIET) and the YAML file they point to.
func Load() (*Config, error) {
	c := &Config{
		VaultDir:      env("OBS_VAULT_DIR", DefaultVaultDir),
		Listen:        env("OBS_LISTEN", DefaultListen),
		ConfigFile:    env("OBS_CONFIG", DefaultConfigFile),
		ScanInterval:  DefaultScanInterval,
		ExternalQuiet: DefaultExternalQuiet,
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
	raw, err := os.ReadFile(c.ConfigFile)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", c.ConfigFile, err)
	}
	if err := yaml.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", c.ConfigFile, err)
	}
	return c, c.finish()
}

func (c *Config) finish() error {
	if len(c.Callers) == 0 {
		return fmt.Errorf("config: at least one caller is required")
	}
	seen := map[string]bool{}
	for _, cl := range c.Callers {
		if cl.Name == "" || len(cl.TokenSHA256) != 64 {
			return fmt.Errorf("config: caller %q needs a name and a 64-hex token_sha256", cl.Name)
		}
		if seen[cl.Name] {
			return fmt.Errorf("config: duplicate caller %q", cl.Name)
		}
		seen[cl.Name] = true
	}
	if len(c.Zones) == 0 {
		c.Zones = zone.Default()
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
