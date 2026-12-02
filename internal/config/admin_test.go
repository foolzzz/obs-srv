package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const h1 = "1111111111111111111111111111111111111111111111111111111111111111"
const h2 = "2222222222222222222222222222222222222222222222222222222222222222"

func inDays(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }

func TestAdminListenValidation(t *testing.T) {
	ok := []string{"", "off", "127.0.0.1:8081", "127.5.5.5:1", "localhost:8081", "[::1]:8081"}
	bad := []string{"0.0.0.0:8081", ":8081", "[::]:8081", "10.0.0.1:8081", "192.168.1.5:8081", "example.com:8081", "8081", "127.0.0.1", "localhost:"}
	for _, a := range ok {
		if err := ValidateAdminListen(a, false); err != nil {
			t.Errorf("%q refused: %v", a, err)
		}
	}
	for _, a := range bad {
		if err := ValidateAdminListen(a, false); err == nil {
			t.Errorf("%q accepted", a)
		}
	}
}

// OBS_ADMIN_ALLOW_PUBLISHED is the only way to a non-loopback admin address.
func TestAdminListenAllowPublished(t *testing.T) {
	for _, a := range []string{"0.0.0.0:6066", ":6066", "[::]:6066", "10.0.0.5:6066", "127.0.0.1:6066", "off", ""} {
		if err := ValidateAdminListen(a, true); err != nil {
			t.Errorf("%q refused with the switch: %v", a, err)
		}
	}
	for _, a := range []string{"6066", "0.0.0.0", "host:"} { // still has to be host:port
		if err := ValidateAdminListen(a, true); err == nil {
			t.Errorf("%q accepted with the switch", a)
		}
	}
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - {name: a, token_sha256: "+hash+"}\n"))
	t.Setenv("OBS_ADMIN_LISTEN", "0.0.0.0:6066")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OBS_ADMIN_ALLOW_PUBLISHED") {
		t.Fatalf("without the switch: %v", err)
	}
	t.Setenv("OBS_ADMIN_ALLOW_PUBLISHED", "true")
	c, err := Load()
	if err != nil || !c.AdminAllowPublished || c.AdminListen != "0.0.0.0:6066" {
		t.Fatalf("with the switch: %+v %v", c, err)
	}
	t.Setenv("OBS_ADMIN_ALLOW_PUBLISHED", "maybe")
	if _, err := Load(); err == nil {
		t.Error("an unparsable OBS_ADMIN_ALLOW_PUBLISHED was accepted")
	}
}

func TestLoadAdminListen(t *testing.T) {
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - {name: a, token_sha256: "+hash+"}\n"))
	c, err := Load()
	if err != nil || c.AdminListen != "off" || c.MetricsListen != "" {
		t.Fatalf("the listeners must be off by default: admin %q metrics %q err=%v", c.AdminListen, c.MetricsListen, err)
	}
	t.Setenv("OBS_ADMIN_LISTEN", "127.0.0.1:8081")
	t.Setenv("OBS_METRICS_LISTEN", "127.0.0.1:9464")
	if c, err = Load(); err != nil || c.AdminListen != "127.0.0.1:8081" || c.MetricsListen != "127.0.0.1:9464" {
		t.Fatalf("explicit listeners: admin %q metrics %q err=%v", c.AdminListen, c.MetricsListen, err)
	}
	t.Setenv("OBS_ADMIN_LISTEN", "")
	t.Setenv("OBS_METRICS_LISTEN", "")
	t.Setenv("OBS_ADMIN_LISTEN", "off")
	if c, err = Load(); err != nil || c.AdminListen != "off" {
		t.Fatalf("off = %q err=%v", c.AdminListen, err)
	}
	t.Setenv("OBS_ADMIN_LISTEN", "0.0.0.0:8081")
	if _, err = Load(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback accepted: %v", err)
	}
}

func TestAdminValidation(t *testing.T) {
	const head = "callers:\n  - {name: a, token_sha256: " + hash + "}\n"
	tests := []struct {
		name, body, wantErr string
	}{
		{"valid", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: " + inDays(90) + "}\n", ""},
		{"expires at the limit", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: " + inDays(364) + "}\n", ""},
		{"already expired is allowed", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: 2020-01-01}\n", ""},
		{"expires missing", head + "admins:\n  - {name: ops, sha256: " + h1 + "}\n", "needs an expires"},
		{"expires too far", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: " + inDays(400) + "}\n", "365 days"},
		{"expires garbage", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: soon}\n", "invalid expires"},
		{"bad name", head + "admins:\n  - {name: \"o p\", sha256: " + h1 + ", expires: " + inDays(5) + "}\n", "invalid admin key name"},
		{"duplicate name", head + "admins:\n  - {name: ops, sha256: " + h1 + ", expires: " + inDays(5) + "}\n  - {name: ops, sha256: " + h2 + ", expires: " + inDays(5) + "}\n", "duplicate admin key"},
		{"bad hash", head + "admins:\n  - {name: ops, sha256: abc, expires: " + inDays(5) + "}\n", "64-hex"},
		{"same hash twice", head + "admins:\n  - {name: a1, sha256: " + h1 + ", expires: " + inDays(5) + "}\n  - {name: a2, sha256: " + h1 + ", expires: " + inDays(5) + "}\n", "same sha256"},
		{"same hash as an api key", head + "admins:\n  - {name: ops, sha256: " + hash + ", expires: " + inDays(5) + "}\n", "same sha256"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := baseCfg().Parse([]byte(tc.body))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestConfigFileInsideASpaceIsRefused(t *testing.T) {
	root := t.TempDir()
	body := "callers:\n  - {name: a, token_sha256: " + hash + "}\n"
	spaces := "spaces:\n  - {name: notes}\n  - {name: default}\n"
	tests := []struct {
		name, file, body string
		wantErr          bool
	}{
		{"legacy single space holds the file", filepath.Join(root, "config.yaml"), body, true},
		{"file in a hidden dir of the legacy space", filepath.Join(root, ".obs-srv", "config.yaml"), body, true},
		{"explicit space holds the file", filepath.Join(root, "notes", "config.yaml"), body + spaces, true},
		{"file below an explicit space", filepath.Join(root, "notes", "x", "config.yaml"), body + spaces, true},
		{"config dir next to the spaces", filepath.Join(root, ".obs-srv", "config.yaml"), body + spaces, false},
		{"config outside the vault", filepath.Join(t.TempDir(), "config.yaml"), body, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{VaultDir: root, ConfigFile: tc.file, ScanInterval: time.Second, ExternalQuiet: time.Second}
			_, err := c.Parse([]byte(tc.body))
			if tc.wantErr != (err != nil) {
				t.Fatalf("err = %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "lies inside space") {
				t.Errorf("err = %v", err)
			}
		})
	}
	// A symlinked path to the vault is still the vault.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	c := &Config{VaultDir: root, ConfigFile: filepath.Join(link, "config.yaml"), ScanInterval: time.Second, ExternalQuiet: time.Second}
	if _, err := c.Parse([]byte(body)); err == nil {
		t.Error("a config reached through a symlink into the vault was accepted")
	}
}

func adminCfg(t *testing.T, extra string) (*Config, string) {
	t.Helper()
	path := write(t, "# keep me\ncallers:\n  - {name: a, token_sha256: "+hash+"}\nallowed_hosts: [localhost]\n"+extra)
	c := &Config{VaultDir: t.TempDir(), ConfigFile: path, ScanInterval: time.Second, ExternalQuiet: time.Second}
	raw, _ := os.ReadFile(path)
	cfg, err := c.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, path
}

func TestEditNeverTouchesAdmins(t *testing.T) {
	admins := "admins:\n  # the ops key\n  - {name: ops, sha256: " + h1 + ", expires: " + inDays(30) + "}\n"
	cfg, path := adminCfg(t, admins)
	if _, err := cfg.Edit(func(d *Doc) error {
		d.Users = append(d.Users, User{Name: "u", Keys: []Key{{Name: "k", SHA256: h2, Spaces: []string{"default"}}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "# the ops key") || !strings.Contains(string(raw), h1) || !strings.Contains(string(raw), "# keep me") {
		t.Errorf("Edit changed the admins section or lost comments:\n%s", raw)
	}
}

func TestEditAdmins(t *testing.T) {
	cfg, path := adminCfg(t, "")
	orig, _ := os.ReadFile(path)
	ch, err := cfg.EditAdmins(func(a *[]Admin) error {
		*a = append(*a, Admin{Name: "ops", SHA256: h1, Expires: inDays(10)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ch.Prev, orig) || len(ch.Next.Admins) != 1 {
		t.Fatalf("change = %+v", ch)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "ops") || !strings.Contains(string(raw), "# keep me") {
		t.Errorf("file = %s", raw)
	}
}

func addOps(a *[]Admin) error {
	*a = append(*a, Admin{Name: "ops", SHA256: h1, Expires: inDays(10)})
	return nil
}

// A failing apply or record step restores the previous file, runs apply again
// for the old content, and returns the step's error.
func TestTransactRollsBackOnStepFailure(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name   string
		steps  func(applied *int) Steps
		applyN int
	}{
		{"apply fails", func(n *int) Steps {
			return Steps{Apply: func() error {
				*n++
				if *n == 1 {
					return boom
				}
				return nil
			}}
		}, 2},
		{"record fails", func(n *int) Steps {
			return Steps{Apply: func() error { *n++; return nil }, Record: func() error { return boom }}
		}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path := adminCfg(t, "")
			orig, _ := os.ReadFile(path)
			var n int
			_, err := cfg.TransactAdmins(addOps, tc.steps(&n))
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
			if now, _ := os.ReadFile(path); !bytes.Equal(now, orig) {
				t.Errorf("file not restored:\n%s", now)
			}
			if n != tc.applyN {
				t.Errorf("apply ran %d times, want %d (once for the change, once for the restore)", n, tc.applyN)
			}
		})
	}
}

// The rollback is a compare-and-swap: if the file no longer holds what the
// transaction wrote, someone else changed it and it must not be overwritten.
func TestTransactRollbackIsCompareAndSwap(t *testing.T) {
	cfg, path := adminCfg(t, "")
	other := []byte("callers:\n  - {name: a, token_sha256: " + hash + "}\n# edited meanwhile\n")
	_, err := cfg.TransactAdmins(addOps, Steps{
		Apply: func() error {
			// An outside writer (not holding the lock) lands before the step fails.
			if err := os.WriteFile(path, other, 0o600); err != nil {
				t.Fatal(err)
			}
			return errors.New("boom")
		},
	})
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *ConflictError", err)
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, other) {
		t.Errorf("the other writer's content was overwritten:\n%s", now)
	}
}

// Steps run under the lock: a second transaction waits for the first to
// finish all of its steps, so the two never interleave.
func TestTransactionsDoNotInterleave(t *testing.T) {
	cfg, _ := adminCfg(t, "")
	inFirst := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := cfg.TransactAdmins(addOps, Steps{Record: func() error {
			note("first-record-start")
			close(inFirst)
			<-release
			note("first-record-end")
			return nil
		}})
		if err != nil {
			t.Error(err)
		}
	}()
	<-inFirst
	second := make(chan struct{})
	go func() {
		defer close(second)
		_, err := cfg.TransactAdmins(func(a *[]Admin) error {
			note("second-edit")
			*a = (*a)[:0]
			return nil
		}, Steps{})
		if err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-second:
		t.Fatal("the second transaction ran while the first was still recording")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-done
	<-second
	if got := strings.Join(order, ","); got != "first-record-start,first-record-end,second-edit" {
		t.Errorf("order = %s", got)
	}
}

func TestEditFollowsSymlinkAndWrites0600(t *testing.T) {
	cfg, path := adminCfg(t, "")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.yaml")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	cfg.ConfigFile = link
	if _, err := cfg.EditAdmins(addOps); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced by a regular file: %v", err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", st.Mode().Perm())
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "ops") {
		t.Error("the symlink's target was not updated")
	}
}

func TestCheckOwner(t *testing.T) {
	_, path := adminCfg(t, "")
	if err := CheckOwner(path); err != nil {
		t.Fatalf("own file refused: %v", err)
	}
	if err := checkOwner(path, os.Geteuid()+1); err == nil || !strings.Contains(err.Error(), "owned by uid") {
		t.Errorf("a file of another user was accepted: %v", err)
	}
}

func TestEditInvalidIsTypedAndLeavesFileIdentical(t *testing.T) {
	cfg, path := adminCfg(t, "")
	orig, _ := os.ReadFile(path)
	_, err := cfg.EditAdmins(func(a *[]Admin) error {
		*a = append(*a, Admin{Name: "ops", SHA256: h1, Expires: inDays(500)})
		return nil
	})
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("err = %v, want *InvalidError", err)
	}
	_, err = cfg.Edit(func(d *Doc) error {
		d.Users = append(d.Users, User{Name: "u", Keys: []Key{{Name: "k", SHA256: h2, Spaces: []string{"nope"}}}})
		return nil
	})
	if !errors.As(err, &inv) {
		t.Fatalf("err = %v, want *InvalidError", err)
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, orig) {
		t.Errorf("file changed:\n%s", now)
	}
	// fn's own error comes back as is.
	boom := errors.New("boom")
	if _, err := cfg.Edit(func(*Doc) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}

func TestImportLimitsFromEnv(t *testing.T) {
	t.Setenv("OBS_CONFIG", write(t, "callers:\n  - {name: a, token_sha256: "+hash+"}\n"))
	c, err := Load()
	if err != nil || c.ImportMaxBytes != DefaultImportMaxBytes || c.ImportMaxFiles != DefaultImportMaxFiles {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	t.Setenv("OBS_IMPORT_MAX_BYTES", "12345")
	t.Setenv("OBS_IMPORT_MAX_FILES", "77")
	if c, err = Load(); err != nil || c.ImportMaxBytes != 12345 || c.ImportMaxFiles != 77 {
		t.Fatalf("from env: %+v %v", c, err)
	}
	for _, bad := range []string{"0", "-5", "lots", "1.5"} {
		t.Setenv("OBS_IMPORT_MAX_BYTES", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OBS_IMPORT_MAX_BYTES") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}
