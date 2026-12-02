package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// fileConfig is ~/.config/obs-cli/config.yaml.
type fileConfig struct {
	Default string                `yaml:"default"`
	Vaults  map[string]vaultEntry `yaml:"vaults"`
	Admin   adminEntry            `yaml:"admin"`
}

// adminEntry is the admin interface's address and admin key file, written by
// `obs-cli admin login`.
type adminEntry struct {
	URL        string `yaml:"url"`
	APIKeyFile string `yaml:"api_key_file"`
}

// vaultEntry is one config entry. token, token_file and token_cmd are the
// former names of api_key, api_key_file and api_key_cmd and still work.
type vaultEntry struct {
	URL        string `yaml:"url"`
	APIKey     string `yaml:"api_key"`
	APIKeyFile string `yaml:"api_key_file"`
	APIKeyCmd  string `yaml:"api_key_cmd"`
	Token      string `yaml:"token"`
	TokenFile  string `yaml:"token_file"`
	TokenCmd   string `yaml:"token_cmd"`
	Space      string `yaml:"space"`
}

// normalize folds the old key names into the new ones. An entry that uses
// both forms is rejected.
func (v vaultEntry) normalize() (vaultEntry, error) {
	pairs := []struct {
		newName, oldName string
		newVal, oldVal   *string
	}{
		{"api_key", "token", &v.APIKey, &v.Token},
		{"api_key_file", "token_file", &v.APIKeyFile, &v.TokenFile},
		{"api_key_cmd", "token_cmd", &v.APIKeyCmd, &v.TokenCmd},
	}
	var oldUsed, newUsed []string
	for _, p := range pairs {
		if *p.newVal != "" {
			newUsed = append(newUsed, p.newName)
		}
		if *p.oldVal != "" {
			oldUsed = append(oldUsed, p.oldName)
		}
	}
	if len(oldUsed) > 0 && len(newUsed) > 0 {
		return v, fmt.Errorf("mixes the old and new key names (%s and %s); use only api_key, api_key_file or api_key_cmd",
			strings.Join(newUsed, ", "), strings.Join(oldUsed, ", "))
	}
	for _, p := range pairs {
		if *p.newVal == "" {
			*p.newVal = *p.oldVal
		}
	}
	return v, nil
}

const apiKeyCmdTimeout = 10 * time.Second

func (e *env) homeDir() string {
	if h := e.getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// configDir is $XDG_CONFIG_HOME/obs-cli when XDG_CONFIG_HOME is set, else
// ~/.config/obs-cli.
func (e *env) configDir() string {
	if x := e.getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "obs-cli")
	}
	return filepath.Join(e.homeDir(), ".config", "obs-cli")
}

func (e *env) configPath() string {
	return filepath.Join(e.configDir(), "config.yaml")
}

// loadConfig reads the config file; a missing file is an empty config.
func (e *env) loadConfig() (fileConfig, error) {
	var cfg fileConfig
	data, err := os.ReadFile(e.configPath())
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", e.configPath(), err)
	}
	return cfg, nil
}

// connection is the resolved server address and credentials.
type connection struct {
	URL    string
	APIKey string
	Space  string
}

// errNotConfigured means neither a URL/API key pair nor a config entry exists.
var errNotConfigured = errors.New("no API key configured")

// resolveConnection applies precedence flags > environment > config file.
// A vault named by --vault, or else by OBS_VAULT, selects a config entry and
// takes precedence over OBS_URL/OBS_API_KEY. OBS_VAULT lets each agent use
// its own entry (and so its own API key) without the key in its environment.
func (e *env) resolveConnection(ctx context.Context, g *globalFlags) (connection, error) {
	var conn connection
	conn.URL, conn.APIKey, conn.Space = g.url, g.apiKey, g.space
	if conn.Space == "" {
		conn.Space = e.getenv("OBS_SPACE")
	}
	if err := checkSpace(conn.Space, "--space/OBS_SPACE"); err != nil {
		return conn, err
	}

	vault := g.vault
	if vault == "" {
		vault = strings.TrimSpace(e.getenv("OBS_VAULT"))
	}
	explicitVault := vault != ""
	if !explicitVault {
		if conn.URL == "" {
			conn.URL = e.getenv("OBS_URL")
		}
		if conn.APIKey == "" {
			conn.APIKey = e.getenv("OBS_API_KEY")
		}
		if conn.APIKey == "" {
			conn.APIKey = e.getenv("OBS_TOKEN") // former name
		}
	}
	if conn.URL != "" && conn.APIKey != "" {
		return conn, nil
	}

	cfg, err := e.loadConfig()
	if err != nil {
		return conn, err
	}
	name := vault
	if name == "" {
		name = cfg.Default
	}
	if name == "" {
		return conn, errNotConfigured
	}
	entry, ok := cfg.Vaults[name]
	if !ok {
		return conn, usageErrorf("vault %q not found in %s", name, e.configPath())
	}
	if conn.Space == "" {
		conn.Space = entry.Space
		if err := checkSpace(conn.Space, fmt.Sprintf("space of vault %q", name)); err != nil {
			return conn, err
		}
	}
	if conn.URL == "" {
		conn.URL = entry.URL
	}
	entry, err = entry.normalize()
	if err != nil {
		return conn, usageErrorf("vault %q %v", name, err)
	}
	if conn.APIKey == "" {
		conn.APIKey, err = e.apiKeyFromEntry(ctx, entry)
		if err != nil {
			return conn, fmt.Errorf("vault %q: %w", name, err)
		}
	}
	if conn.URL == "" {
		return conn, usageErrorf("vault %q has no url", name)
	}
	if conn.APIKey == "" {
		return conn, usageErrorf("vault %q has no api_key, api_key_file or api_key_cmd", name)
	}
	return conn, nil
}

// apiKeyFromEntry reads the key of a normalized entry.
func (e *env) apiKeyFromEntry(ctx context.Context, v vaultEntry) (string, error) {
	switch {
	case v.APIKey != "":
		return v.APIKey, nil
	case v.APIKeyFile != "":
		data, err := os.ReadFile(e.expandHome(v.APIKeyFile))
		if err != nil {
			return "", fmt.Errorf("read api_key_file: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	case v.APIKeyCmd != "":
		ctx, cancel := context.WithTimeout(ctx, apiKeyCmdTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", v.APIKeyCmd)
		cmd.Stderr = e.stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("api_key_cmd failed: %w", err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	return "", nil
}

func (e *env) expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return filepath.Join(e.homeDir(), strings.TrimPrefix(p, "~"))
	}
	return p
}

// checkSpace rejects a malformed space name before any request is made.
func checkSpace(space, what string) error {
	if space != "" && !api.ValidSpaceName(space) {
		return usageErrorf("%s: invalid space name %q (lowercase letters, digits and '-', 1 to 32 characters)", what, space)
	}
	return nil
}
