package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const hash = "0000000000000000000000000000000000000000000000000000000000000000"

func TestLoad(t *testing.T) {
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - name: a\n    token_sha256: "+hash+"\n"))
	t.Setenv("OBS_READONLY", "true")
	t.Setenv("OBS_SCAN_INTERVAL", "5s")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ReadOnly || c.ScanInterval.Seconds() != 5 || c.VaultDir != DefaultVaultDir || len(c.Zones) == 0 ||
		c.MaxReadBytes != DefaultMaxReadBytes || c.ExternalAuthor != "external" {
		t.Errorf("unexpected config: %+v", c)
	}
	if c.CallerHashes()["a"] != hash {
		t.Error("caller hash missing")
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]string{
		"no callers": "callers: []\n",
		"short hash": "callers:\n  - name: a\n    token_sha256: abc\n",
		"duplicate":  "callers:\n  - {name: a, token_sha256: " + hash + "}\n  - {name: a, token_sha256: " + hash + "}\n",
		"bad yaml":   "callers: [\n",
	}
	for name, body := range cases {
		t.Setenv("OBS_CONFIG", write(t, body))
		if _, err := Load(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	t.Setenv("OBS_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Errorf("missing file: %v", err)
	}
}
