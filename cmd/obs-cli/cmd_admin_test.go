package main

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
)

func readAll(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const cliAdminToken = "obs_cli-test-admin"

// adminServer serves the real admin handler over a scratch catalog seeded
// with a vault, a user with a key and an admin key. It returns the catalog
// file.
func adminServer(t *testing.T) (srv *httptest.Server, catPath string) {
	t.Helper()
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cat, err := catalog.Open(ctx, catalog.Options{DataDir: filepath.Join(t.TempDir(), "data"), Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cat.Close() })
	seed, err := catalog.ParseSeed("seed.yaml", []byte("vaults:\n  - {name: notes, description: Notes}\nusers:\n  - name: alice\n    keys:\n      - {name: laptop, sha256: "+strings.Repeat("a", 64)+", vaults: [notes]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Import(ctx, seed, nil); err != nil {
		t.Fatal(err)
	}
	reg := auth.NewRegistry([]auth.Entry{{User: "admin", Key: "root", SHA256: auth.HashToken(cliAdminToken)}})
	srv = httptest.NewServer(admin.New(admin.Deps{Catalog: cat, Admins: func() *auth.Registry { return reg }, Logger: quiet}))
	t.Cleanup(srv.Close)
	return srv, cat.Path()
}

func TestAdminCLI(t *testing.T) {
	srv, catPath := adminServer(t)
	home := t.TempDir()
	envs := map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": cliAdminToken}
	cli := func(args ...string) result { return runCLI(t, home, envs, "", args...) }
	ok := func(args ...string) string {
		t.Helper()
		r := cli(args...)
		if r.code != 0 {
			t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, r.code, r.stdout, r.stderr)
		}
		return r.stdout
	}

	if out := ok("admin", "vault", "list"); !strings.Contains(out, "notes") || !strings.Contains(out, "Notes") {
		t.Errorf("vault list = %q", out)
	}
	if out := ok("admin", "vault", "add", "recipes", "--description", "Recipes and menus"); !strings.Contains(out, "vault recipes added") {
		t.Errorf("vault add = %q", out)
	}
	if out := ok("admin", "vault", "update", "recipes", "--description", "Menus"); !strings.Contains(out, "updated") {
		t.Errorf("vault update = %q", out)
	}
	if r := cli("admin", "vault", "update", "recipes"); r.code != exitUsage {
		t.Errorf("update without --description: exit %d", r.code)
	}
	ok("admin", "user", "add", "bot")
	if out := ok("admin", "user", "list"); !strings.Contains(out, "bot") || !strings.Contains(out, "alice") {
		t.Errorf("user list = %q", out)
	}
	if out := ok("admin", "user", "disable", "bot"); !strings.Contains(out, "disabled") {
		t.Errorf("disable = %q", out)
	}
	if out := ok("admin", "user", "list"); !regexp.MustCompile(`bot\s+0\s+disabled`).MatchString(out) {
		t.Errorf("user list after disable = %q", out)
	}
	ok("admin", "user", "enable", "bot")

	// key add: the key goes to stdout, the warning to stderr, the catalog never holds the key.
	r := cli("admin", "key", "add", "--user", "bot", "--name", "main", "--vault", "notes", "--vault", "recipes", "--expires", time.Now().UTC().AddDate(0, 6, 0).Format("2006-01-02"))
	if r.code != 0 {
		t.Fatalf("key add: %d %s", r.code, r.stderr)
	}
	m := regexp.MustCompile(`(?m)^key:\s+(obs_\S{43})$`).FindStringSubmatch(r.stdout)
	if m == nil || !strings.Contains(r.stdout, "notes,recipes") {
		t.Fatalf("key add stdout = %q", r.stdout)
	}
	if !strings.Contains(r.stderr, "shown once") || strings.Contains(r.stderr, m[1]) {
		t.Errorf("key add stderr = %q", r.stderr)
	}
	if raw := readAll(t, catPath) + readAll(t, catPath+"-wal"); strings.Contains(raw, m[1]) || !strings.Contains(raw, auth.HashToken(m[1])) {
		t.Errorf("the catalog must hold the hash and never the key")
	}
	if out := ok("admin", "key", "list"); strings.Contains(out, m[1]) || strings.Contains(out, auth.HashToken(m[1])) || !regexp.MustCompile(`bot\s+main\s+notes,recipes`).MatchString(out) {
		t.Errorf("key list = %q", out)
	}
	if out := ok("admin", "key", "unbind", "--user", "bot", "--name", "main", "--vault", "recipes"); !strings.Contains(out, "vaults notes") {
		t.Errorf("unbind = %q", out)
	}
	if out := ok("admin", "key", "bind", "--user", "bot", "--name", "main", "--vault", "recipes"); !strings.Contains(out, "notes,recipes") {
		t.Errorf("bind = %q", out)
	}
	if r := cli("admin", "key", "revoke", "--user", "bot", "--name", "main"); r.code != 0 || !strings.Contains(r.stdout, "revoked") {
		t.Errorf("revoke = %+v", r)
	}
	if r := cli("admin", "key", "revoke", "--user", "bot", "--name", "main"); r.code != exitNotFound {
		t.Errorf("second revoke: exit %d", r.code)
	}

	// spaces of a vault: add, list, update, remove.
	if out := ok("admin", "space", "list", "--vault", "recipes"); !strings.Contains(out, "no spaces") {
		t.Errorf("space list of a new vault = %q", out)
	}
	if out := ok("admin", "space", "add", "--vault", "recipes", "inbox", "--prefix", "inbox/", "--untrusted", "--git=false", "--search-default=false", "--description", "Imports"); !strings.Contains(out, "space inbox added to vault recipes") {
		t.Errorf("space add = %q", out)
	}
	ok("admin", "space", "add", "--vault", "recipes", "mine", "--prefix", "mine", "--write", "flag", "--flag", "allow_mine")
	out := ok("admin", "space", "list", "--vault", "recipes")
	if !regexp.MustCompile(`inbox\s+inbox/\s+allow\s+no\s+no\s+untrusted\s+Imports`).MatchString(out) || !regexp.MustCompile(`mine\s+mine/\s+flag allow_mine\s+yes\s+yes\s+trusted`).MatchString(out) {
		t.Errorf("space list = %q", out)
	}
	if out := ok("admin", "space", "update", "--vault", "recipes", "mine", "--write", "deny"); !strings.Contains(out, "write deny") {
		t.Errorf("space update = %q", out)
	}
	if r := cli("admin", "space", "update", "--vault", "recipes", "mine"); r.code != exitUsage || !strings.Contains(r.stderr, "nothing to change") {
		t.Errorf("space update without changes = %+v", r)
	}
	if r := cli("admin", "space", "add", "--vault", "recipes", "x", "--prefix", "../x/"); r.code == 0 || !strings.Contains(r.stderr, "'..'") {
		t.Errorf("space add with a bad prefix = %+v", r)
	}
	ok("admin", "space", "remove", "--vault", "recipes", "mine")
	if out := ok("admin", "space", "list", "--vault", "recipes", "--json"); strings.Contains(out, `"mine"`) || !strings.Contains(out, `"inbox"`) {
		t.Errorf("space list after remove = %q", out)
	}

	if out := ok("admin", "vault", "remove", "recipes"); !strings.Contains(out, "stays") {
		t.Errorf("vault remove = %q", out)
	}

	// The catalog backup is a SQLite file, private.
	backup := filepath.Join(t.TempDir(), "catalog.db")
	if out := ok("admin", "catalog-backup", "-o", backup); !strings.Contains(out, "keep it private") {
		t.Errorf("catalog-backup = %q", out)
	}
	if raw := readAll(t, backup); !strings.HasPrefix(raw, "SQLite format 3") {
		t.Errorf("backup is not a SQLite file")
	}
	if st, err := os.Stat(backup); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("backup mode: %v %v", st, err)
	}

	// audit lists the changes, newest first.
	out = ok("admin", "audit", "--limit", "3")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.Contains(lines[1], "root") || !strings.Contains(lines[1], "catalog.backup") || !strings.Contains(lines[1], "127.0.0.1") ||
		!strings.Contains(lines[2], "vault.remove") || !strings.Contains(lines[3], "recipes/mine") {
		t.Errorf("audit = %q", out)
	}

	// --json prints the raw response.
	if out := ok("admin", "key", "list", "--json"); !strings.Contains(out, `"keys"`) {
		t.Errorf("--json = %q", out)
	}
	if out := ok("--json", "admin", "user", "list"); !strings.Contains(out, `"users"`) {
		t.Errorf("global --json = %q", out)
	}
}

func TestAdminCLIErrors(t *testing.T) {
	srv, _ := adminServer(t)
	home := t.TempDir()
	good := map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": cliAdminToken}

	tests := []struct {
		name string
		env  map[string]string
		args []string
		code int
		want string
	}{
		{"no token", map[string]string{"OBS_ADMIN_URL": srv.URL}, []string{"admin", "key", "list"}, exitUsage, "OBS_ADMIN_KEY"},
		{"wrong token", map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": "obs_nope"}, []string{"admin", "key", "list"}, exitError, "unauthorized"},
		{"normal OBS_TOKEN is not used", map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_TOKEN": cliAdminToken}, []string{"admin", "key", "list"}, exitUsage, "OBS_ADMIN_KEY"},
		{"unreachable", map[string]string{"OBS_ADMIN_URL": "http://127.0.0.1:1", "OBS_ADMIN_KEY": cliAdminToken}, []string{"admin", "key", "list"}, exitError, "127.0.0.1:1"},
		{"no subcommand", good, []string{"admin"}, exitUsage, "usage: obs-cli admin"},
		{"unknown subcommand", good, []string{"admin", "frob"}, exitUsage, "unknown admin command"},
		{"key add without vault", good, []string{"admin", "key", "add", "--user", "alice", "--name", "x"}, exitUsage, "--vault"},
		{"key add without user", good, []string{"admin", "key", "add", "--name", "x", "--vault", "notes"}, exitUsage, "--user"},
		{"vault add without name", good, []string{"admin", "vault", "add"}, exitUsage, "vault name"},
		{"unknown user", good, []string{"admin", "user", "disable", "ghost"}, exitNotFound, "not_found"},
		{"conflict", good, []string{"admin", "vault", "add", "notes"}, exitConflict, "already exists"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := runCLI(t, home, tc.env, "", tc.args...)
			if r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
				t.Errorf("exit %d (want %d), stderr %q (want %q)", r.code, tc.code, r.stderr, tc.want)
			}
		})
	}

	// The token can come from a file.
	file := filepath.Join(t.TempDir(), ".admin.key")
	if err := os.WriteFile(file, []byte(cliAdminToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, home, map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY_FILE": file}, "", "admin", "vault", "list")
	if r.code != 0 {
		t.Errorf("token file: %+v", r)
	}
	// help
	if r := runCLI(t, home, nil, "", "admin", "help"); r.code != 0 || !strings.Contains(r.stdout, "admin key add") {
		t.Errorf("admin help = %+v", r)
	}
	if r := runCLI(t, home, nil, "", "help"); !strings.Contains(r.stdout, "admin audit") {
		t.Errorf("top usage lacks the admin commands: %q", r.stdout)
	}
}

// The admin key is never sent in clear text over a network: plain http only
// to a loopback host.
func TestAdminURLCheck(t *testing.T) {
	tests := []struct {
		url string
		ok  bool
	}{
		{"http://127.0.0.1:8081", true},
		{"http://localhost:8081", true},
		{"http://[::1]:8081", true},
		{"https://127.0.0.1:1", true},
		{"http://10.0.0.5:8081", false},
		{"http://admin.example.com", false},
		{"http://0.0.0.0:8081", false},
		{"ftp://127.0.0.1", false},
		{"127.0.0.1:8081", false},
		{"", true}, // empty means the default
	}
	for _, tc := range tests {
		t.Run(tc.url, func(t *testing.T) {
			r := runCLI(t, t.TempDir(), map[string]string{"OBS_ADMIN_URL": tc.url, "OBS_ADMIN_KEY": "obs_x"}, "", "admin", "vault", "list")
			refused := r.code == exitUsage && strings.Contains(r.stderr, "admin URL")
			if tc.ok == refused {
				t.Errorf("exit %d stderr %q, want refused=%v", r.code, r.stderr, !tc.ok)
			}
		})
	}
}
