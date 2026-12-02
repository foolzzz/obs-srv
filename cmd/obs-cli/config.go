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
}

type vaultEntry struct {
	URL       string `yaml:"url"`
	Token     string `yaml:"token"`
	TokenFile string `yaml:"token_file"`
	TokenCmd  string `yaml:"token_cmd"`
	Space     string `yaml:"space"`
}

const tokenCmdTimeout = 10 * time.Second

func (e *env) homeDir() string {
	if h := e.getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func (e *env) configPath() string {
	return filepath.Join(e.homeDir(), ".config", "obs-cli", "config.yaml")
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
	URL   string
	Token string
	Space string
}

// resolveConnection applies precedence flags > environment > config file.
// An explicit --vault selects a config entry and takes precedence over
// OBS_URL/OBS_TOKEN, since it is itself a flag.
func (e *env) resolveConnection(ctx context.Context, g *globalFlags) (connection, error) {
	var conn connection
	conn.URL, conn.Token, conn.Space = g.url, g.token, g.space
	if conn.Space == "" {
		conn.Space = e.getenv("OBS_SPACE")
	}
	if err := checkSpace(conn.Space, "--space/OBS_SPACE"); err != nil {
		return conn, err
	}

	explicitVault := g.vault != ""
	if !explicitVault {
		if conn.URL == "" {
			conn.URL = e.getenv("OBS_URL")
		}
		if conn.Token == "" {
			conn.Token = e.getenv("OBS_TOKEN")
		}
	}
	if conn.URL != "" && conn.Token != "" {
		return conn, nil
	}

	cfg, err := e.loadConfig()
	if err != nil {
		return conn, err
	}
	name := g.vault
	if name == "" {
		name = cfg.Default
	}
	if name == "" {
		if conn.URL == "" {
			return conn, usageErrorf("no server configured: set OBS_URL and OBS_TOKEN, or create %s", e.configPath())
		}
		return conn, usageErrorf("no token: set OBS_TOKEN or configure a vault in %s", e.configPath())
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
	if conn.Token == "" {
		conn.Token, err = e.tokenFromEntry(ctx, entry)
		if err != nil {
			return conn, fmt.Errorf("vault %q: %w", name, err)
		}
	}
	if conn.URL == "" {
		return conn, usageErrorf("vault %q has no url", name)
	}
	if conn.Token == "" {
		return conn, usageErrorf("vault %q has no token, token_file or token_cmd", name)
	}
	return conn, nil
}

func (e *env) tokenFromEntry(ctx context.Context, v vaultEntry) (string, error) {
	switch {
	case v.Token != "":
		return v.Token, nil
	case v.TokenFile != "":
		data, err := os.ReadFile(e.expandHome(v.TokenFile))
		if err != nil {
			return "", fmt.Errorf("read token_file: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	case v.TokenCmd != "":
		ctx, cancel := context.WithTimeout(ctx, tokenCmdTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", v.TokenCmd)
		cmd.Stderr = e.stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("token_cmd failed: %w", err)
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
