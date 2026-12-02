package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// clearEnv unsets every variable Load reads, so the host environment does not
// leak into a test.
func clearEnv(t *testing.T) {
	for _, k := range []string{"OBS_DATA_DIR", "OBS_VAULT_DIR", "OBS_LISTEN", "OBS_ADMIN_LISTEN", "OBS_ADMIN_ALLOW_PUBLISHED",
		"OBS_METRICS_LISTEN", "OBS_READONLY", "OBS_SCAN_INTERVAL", "OBS_EXTERNAL_QUIET", "OBS_IMPORT_MAX_BYTES",
		"OBS_IMPORT_MAX_FILES", "OBS_SEED", "OBS_CONFIG", "OBS_ALLOWED_HOSTS", "OBS_ALLOWED_ORIGINS", "OBS_MAX_READ_BYTES",
		"OBS_EXTERNAL_AUTHOR", "OBS_TZ"} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		DataDir: DefaultDataDir, Listen: DefaultListen, AdminListen: DefaultAdminListen, ScanInterval: DefaultScanInterval,
		ExternalQuiet: DefaultExternalQuiet, ImportMaxBytes: DefaultImportMaxBytes, ImportMaxFiles: DefaultImportMaxFiles,
		Seed: DefaultSeedFile, MaxReadBytes: DefaultMaxReadBytes, ExternalAuthor: DefaultExternalAuthor,
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("defaults:\n%+v\nwant\n%+v", c, want)
	}
	if c.AdminEnabled() {
		t.Error("admin listener on by default")
	}
}

func TestLoadFromEnv(t *testing.T) {
	clearEnv(t)
	for k, v := range map[string]string{
		"OBS_DATA_DIR": "/srv/data", "OBS_LISTEN": "127.0.0.1:1", "OBS_ADMIN_LISTEN": "127.0.0.1:2",
		"OBS_METRICS_LISTEN": "127.0.0.1:3", "OBS_READONLY": "true", "OBS_SCAN_INTERVAL": "5s", "OBS_EXTERNAL_QUIET": "1m",
		"OBS_IMPORT_MAX_BYTES": "100", "OBS_IMPORT_MAX_FILES": "7", "OBS_SEED": "/s.yaml", "OBS_CONFIG": "/c.yaml",
		"OBS_ALLOWED_HOSTS": " a.example , b.example:8080,,", "OBS_ALLOWED_ORIGINS": "https://a.example",
		"OBS_MAX_READ_BYTES": "1000", "OBS_EXTERNAL_AUTHOR": "ext", "OBS_TZ": "Asia/Shanghai",
	} {
		t.Setenv(k, v)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		DataDir: "/srv/data", Listen: "127.0.0.1:1", AdminListen: "127.0.0.1:2", MetricsListen: "127.0.0.1:3", ReadOnly: true,
		ScanInterval: 5 * time.Second, ExternalQuiet: time.Minute, ImportMaxBytes: 100, ImportMaxFiles: 7, Seed: "/s.yaml",
		AllowedHosts: []string{"a.example", "b.example:8080"}, AllowedOrigins: []string{"https://a.example"},
		MaxReadBytes: 1000, ExternalAuthor: "ext", Timezone: "Asia/Shanghai",
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("from env:\n%+v\nwant\n%+v", c, want)
	}
}

func TestSeedAndDataDirFallbacks(t *testing.T) {
	for _, tc := range []struct{ seed, config, data, old, wantSeed, wantData string }{
		{"", "", "", "", DefaultSeedFile, DefaultDataDir},
		{"", "/c.yaml", "", "/old", "/c.yaml", "/old"},
		{"/s.yaml", "/c.yaml", "/new", "/old", "/s.yaml", "/new"},
	} {
		clearEnv(t)
		t.Setenv("OBS_SEED", tc.seed)
		t.Setenv("OBS_CONFIG", tc.config)
		t.Setenv("OBS_DATA_DIR", tc.data)
		t.Setenv("OBS_VAULT_DIR", tc.old)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.Seed != tc.wantSeed || c.DataDir != tc.wantData {
			t.Errorf("%+v: seed %q data %q", tc, c.Seed, c.DataDir)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	for k, v := range map[string]string{
		"OBS_READONLY":         "maybe",
		"OBS_SCAN_INTERVAL":    "soon",
		"OBS_EXTERNAL_QUIET":   "-1s",
		"OBS_IMPORT_MAX_BYTES": "0",
		"OBS_MAX_READ_BYTES":   "lots",
		"OBS_TZ":               "Mars/Olympus",
		"OBS_ADMIN_LISTEN":     "0.0.0.0:6066",
	} {
		t.Run(k, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(k, v)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("err = %v, want one naming %s", err, k)
			}
		})
	}
}

func TestValidateAdminListen(t *testing.T) {
	for _, tc := range []struct {
		addr      string
		published bool
		ok        bool
	}{
		{"off", false, true}, {"", false, true}, {"127.0.0.1:6066", false, true}, {"[::1]:6066", false, true},
		{"localhost:6066", false, true}, {"0.0.0.0:6066", false, false}, {"0.0.0.0:6066", true, true}, {"6066", false, false},
	} {
		if err := ValidateAdminListen(tc.addr, tc.published); (err == nil) != tc.ok {
			t.Errorf("%q published=%v: %v", tc.addr, tc.published, err)
		}
	}
}
