package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func adminWhoamiServer(t *testing.T) *fakeServer {
	t.Helper()
	f := newFakeServer(t)
	exp := time.Now().UTC().AddDate(0, 1, 0)
	f.responses[api.PathAdminWhoami] = api.AdminWhoamiResponse{Key: "root", Expires: &exp}
	return f
}

func adminDir(xdg string) string { return filepath.Join(xdg, "obs-cli") }

func TestAdminLoginInteractive(t *testing.T) {
	f := adminWhoamiServer(t)
	home, xdg := t.TempDir(), filepath.Join(t.TempDir(), "xdg")
	r, asked := runLogin(t, loginOpts{home: home, xdg: xdg, tty: true, stdin: f.URL + "\n", secret: "obs_adminsecret"}, "admin", "login")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if !*asked {
		t.Error("the key was not read through the no-echo reader")
	}
	if !strings.Contains(r.stdout, "Connected: admin key=root, expires ") || !strings.Contains(r.stdout, "Saved to "+filepath.Join(adminDir(xdg), "config.yaml")) {
		t.Errorf("stdout:\n%s", r.stdout)
	}
	if strings.Contains(r.stdout+r.stderr, "obs_adminsecret") {
		t.Error("the key was printed")
	}
	if f.last.Header.Get("Authorization") != "Bearer obs_adminsecret" || f.last.URL.Path != api.PathAdminWhoami {
		t.Errorf("verified with %s %q", f.last.URL.Path, f.last.Header.Get("Authorization"))
	}
	keyFile := filepath.Join(adminDir(xdg), ".admin.key")
	if b, _ := os.ReadFile(keyFile); strings.TrimSpace(string(b)) != "obs_adminsecret" {
		t.Errorf("key file = %q", b)
	}
	if m := mode(t, keyFile); m != 0o600 {
		t.Errorf("key file mode %o", m)
	}
	if m := mode(t, filepath.Join(adminDir(xdg), "config.yaml")); m != 0o600 {
		t.Errorf("config mode %o", m)
	}
	if m := mode(t, adminDir(xdg)); m != 0o700 {
		t.Errorf("dir mode %o", m)
	}
	cfg, _ := os.ReadFile(filepath.Join(adminDir(xdg), "config.yaml"))
	if !strings.Contains(string(cfg), "admin:") || !strings.Contains(string(cfg), f.URL) || !strings.Contains(string(cfg), keyFile) || strings.Contains(string(cfg), "obs_adminsecret") {
		t.Errorf("config:\n%s", cfg)
	}
	if ents, _ := os.ReadDir(adminDir(xdg)); len(ents) != 2 {
		t.Errorf("leftover files: %v", ents)
	}
	// The saved entry is what the next admin command uses.
	r2, _ := runLogin(t, loginOpts{home: home, xdg: xdg}, "admin", "whoami")
	if r2.code != exitOK || !strings.Contains(r2.stdout, "admin key: root") {
		t.Fatalf("admin whoami with the saved entry: exit %d %q %q", r2.code, r2.stdout, r2.stderr)
	}
}

func TestAdminLoginRejectedAndUnreachableWriteNothing(t *testing.T) {
	f := adminWhoamiServer(t)
	f.status, f.errBody = 401, `{"error":{"code":"unauthorized","message":"bad key"}}`
	home := t.TempDir()
	r, _ := runLogin(t, loginOpts{home: home, tty: true, stdin: f.URL + "\n", secret: "obs_bad"}, "admin", "login")
	if r.code != exitUsage || !strings.Contains(r.stderr, "the admin key was rejected") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Errorf("config dir was created: %v", err)
	}
	url := f.URL
	f.Close()
	r, _ = runLogin(t, loginOpts{home: home, stdin: "obs_k\n"}, "admin", "login", "--url", url, "--api-key-stdin")
	if r.code != exitError || !strings.Contains(r.stderr, "cannot reach") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Errorf("config dir was created: %v", err)
	}
}

func TestAdminLoginStdinAndDefaults(t *testing.T) {
	f := adminWhoamiServer(t)
	home := t.TempDir()
	r, asked := runLogin(t, loginOpts{home: home, stdin: "obs_fromstdin\n"}, "admin", "login", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK || *asked {
		t.Fatalf("exit %d asked=%v: %s", r.code, *asked, r.stderr)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".config", "obs-cli", ".admin.key")); strings.TrimSpace(string(b)) != "obs_fromstdin" {
		t.Errorf("key file = %q", b)
	}
	// Without --url, OBS_ADMIN_URL and then the default (port 6066) apply.
	home2 := t.TempDir()
	r, _ = runLogin(t, loginOpts{home: home2, stdin: "obs_k\n", environ: map[string]string{"OBS_ADMIN_URL": f.URL}}, "admin", "login", "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("OBS_ADMIN_URL: exit %d %s", r.code, r.stderr)
	}
	if defaultAdminURL != "http://127.0.0.1:6066" {
		t.Errorf("default admin URL = %s", defaultAdminURL)
	}
	// A terminal is needed without --api-key-stdin.
	r, _ = runLogin(t, loginOpts{home: t.TempDir()}, "admin", "login")
	if r.code != exitUsage || !strings.Contains(r.stderr, "needs a terminal") {
		t.Errorf("exit %d %q", r.code, r.stderr)
	}
}

// The key is never sent in clear text to a non-loopback host: the check runs
// before any request, and nothing is saved.
func TestAdminLoginRefusesPlainHTTPToANetworkHost(t *testing.T) {
	home := t.TempDir()
	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_k\n"}, "admin", "login", "--url", "http://10.1.2.3:6066", "--api-key-stdin")
	if r.code != exitUsage || !strings.Contains(r.stderr, "plain http") {
		t.Fatalf("exit %d %q", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Error("something was saved")
	}
}

func TestAdminLoginOverwriteKeepsOtherEntriesAndVaultNameAdminIsReserved(t *testing.T) {
	f := adminWhoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("default: main\nvaults:\n  main: {url: \"http://x\", api_key_file: /k}\n"), 0o600)
	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_one\n"}, "admin", "login", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatal(r.stderr)
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if !strings.Contains(string(cfg), "main:") || !strings.Contains(string(cfg), "default: main") || !strings.Contains(string(cfg), "admin:") {
		t.Errorf("config:\n%s", cfg)
	}
	// Interactive overwrite asks first; "n" changes nothing.
	r, _ = runLogin(t, loginOpts{home: home, tty: true, stdin: "n\n", secret: "obs_two"}, "admin", "login")
	if r.code != exitError || !strings.Contains(r.stdout, "Overwrite?") {
		t.Fatalf("exit %d %q", r.code, r.stdout)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".admin.key")); strings.TrimSpace(string(b)) != "obs_one" {
		t.Errorf("key file changed: %q", b)
	}
	// .admin.key is the admin key's file, so no vault may be called admin.
	r, _ = runLogin(t, loginOpts{home: home, stdin: "obs_k\n"}, "login", "--vault", "admin", "--url", f.URL, "--api-key-stdin")
	if r.code != exitUsage || !strings.Contains(r.stderr, "reserved") {
		t.Errorf("vault named admin: exit %d %q", r.code, r.stderr)
	}
}

func TestAdminLogout(t *testing.T) {
	f := adminWhoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	if r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_k\n"}, "admin", "login", "--url", f.URL, "--api-key-stdin"); r.code != exitOK {
		t.Fatal(r.stderr)
	}
	r, _ := runLogin(t, loginOpts{home: home}, "admin", "logout")
	if r.code != exitOK {
		t.Fatalf("exit %d %s", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".admin.key")); !os.IsNotExist(err) {
		t.Error(".admin.key still exists")
	}
	if cfg, _ := os.ReadFile(filepath.Join(dir, "config.yaml")); strings.Contains(string(cfg), "admin") {
		t.Errorf("config still has the admin entry:\n%s", cfg)
	}
	r, _ = runLogin(t, loginOpts{home: home}, "admin", "logout")
	if r.code != exitNotFound {
		t.Errorf("second logout: exit %d", r.code)
	}
	// A key file outside the config dir is never deleted.
	outside := filepath.Join(home, "elsewhere.key")
	os.WriteFile(outside, []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("admin: {url: \"http://127.0.0.1:6066\", api_key_file: "+outside+"}\n"), 0o600)
	if r, _ = runLogin(t, loginOpts{home: home}, "admin", "logout"); r.code != exitOK {
		t.Fatalf("exit %d", r.code)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a key file outside the config dir was deleted")
	}
}

// Environment beats the config entry, field by field.
func TestAdminPrecedenceEnvOverConfig(t *testing.T) {
	cfgSrv, envSrv := adminWhoamiServer(t), adminWhoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, ".admin.key"), []byte("obs_fromfile\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("admin: {url: \""+cfgSrv.URL+"\", api_key_file: "+filepath.Join(dir, ".admin.key")+"}\n"), 0o600)
	keyFileEnv := filepath.Join(home, "env.key")
	os.WriteFile(keyFileEnv, []byte("obs_fromenvfile\n"), 0o600)

	auth := func(f *fakeServer) string { return f.last.Header.Get("Authorization") }
	tests := []struct {
		name    string
		environ map[string]string
		srv     *fakeServer
		wantKey string
	}{
		{"config only", nil, cfgSrv, "Bearer obs_fromfile"},
		{"env url over config url", map[string]string{"OBS_ADMIN_URL": envSrv.URL}, envSrv, "Bearer obs_fromfile"},
		{"env key over config key", map[string]string{"OBS_ADMIN_KEY": "obs_fromenv"}, cfgSrv, "Bearer obs_fromenv"},
		{"env key file over config key", map[string]string{"OBS_ADMIN_KEY_FILE": keyFileEnv}, cfgSrv, "Bearer obs_fromenvfile"},
		{"env key beats env key file", map[string]string{"OBS_ADMIN_KEY": "obs_fromenv", "OBS_ADMIN_KEY_FILE": keyFileEnv}, cfgSrv, "Bearer obs_fromenv"},
		{"both from env", map[string]string{"OBS_ADMIN_URL": envSrv.URL, "OBS_ADMIN_KEY": "obs_both"}, envSrv, "Bearer obs_both"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.srv.last = nil
			r, _ := runLogin(t, loginOpts{home: home, environ: tc.environ}, "admin", "whoami")
			if r.code != exitOK || tc.srv.last == nil {
				t.Fatalf("exit %d stderr %q (server reached: %v)", r.code, r.stderr, tc.srv.last != nil)
			}
			if got := auth(tc.srv); got != tc.wantKey {
				t.Errorf("Authorization = %q, want %q", got, tc.wantKey)
			}
		})
	}
}

func TestAdminNoKeyConfigured(t *testing.T) {
	r, asked := runLogin(t, loginOpts{home: t.TempDir(), stdin: "y\n"}, "admin", "space", "list")
	if r.code != exitUsage || !strings.Contains(r.stderr, `run "obs-cli admin login"`) || r.stdout != "" || *asked {
		t.Fatalf("non-TTY: exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	// On a terminal the login is offered, and the original command then runs.
	f := adminWhoamiServer(t)
	f.responses[api.PathAdminSpaces] = api.AdminSpacesResponse{Spaces: []api.AdminSpace{{Name: "notes", Dir: "/vault/notes"}}}
	r, _ = runLogin(t, loginOpts{home: t.TempDir(), tty: true, stdin: "\n" + f.URL + "\n", secret: "obs_first"}, "admin", "space", "list")
	if r.code != exitOK || !strings.Contains(r.stdout, "No admin key configured.") || !strings.Contains(r.stdout, "notes") {
		t.Fatalf("TTY: exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	r, _ = runLogin(t, loginOpts{home: t.TempDir(), tty: true, stdin: "n\n"}, "admin", "space", "list")
	if r.code != exitUsage {
		t.Errorf("declined: exit %d", r.code)
	}
	// login and logout never trigger the first-run offer.
	for _, args := range [][]string{{"admin", "logout"}, {"admin", "help"}} {
		r, _ := runLogin(t, loginOpts{home: t.TempDir(), tty: true}, args...)
		if strings.Contains(r.stdout+r.stderr, "No admin key configured") {
			t.Errorf("%v offered a login", args)
		}
	}
}

// bundleServer serves fixed bytes on the backup and archive paths.
func bundleServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer obs_k" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"code":"unauthorized","message":"no"}}`)
			return
		}
		if r.URL.Query().Get("space") == "ghost" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":{"code":"not_found","message":"no space"}}`)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAdminBackupAndArchiveCommands(t *testing.T) {
	srv := bundleServer(t, "BUNDLE-BYTES")
	home := t.TempDir()
	environ := map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": "obs_k"}
	work := t.TempDir()
	t.Chdir(work)
	today := time.Now().Format("2006-01-02")

	r := runCLI(t, home, environ, "", "admin", "backup", "--space", "notes")
	want := "obs-srv-notes-" + today + ".bundle"
	if b, err := os.ReadFile(want); err != nil || string(b) != "BUNDLE-BYTES" {
		t.Fatalf("default bundle file: %q %v\n%s%s", b, err, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "restore: git clone "+want) || !strings.Contains(r.stdout, "SPACE=notes") {
		t.Errorf("no restore hint:\n%s", r.stdout)
	}
	r = runCLI(t, home, environ, "", "admin", "archive", "--space", "notes")
	if _, err := os.Stat("obs-srv-notes-" + today + ".tar.gz"); err != nil {
		t.Fatalf("default archive file: %v\n%s%s", err, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "tar -C <dir> -xzf") {
		t.Errorf("no restore hint:\n%s", r.stdout)
	}
	out := filepath.Join(work, "x", "mine.bundle")
	os.MkdirAll(filepath.Dir(out), 0o755)
	if r = runCLI(t, home, environ, "", "admin", "backup", "--space", "notes", "-o", out); r.code != exitOK {
		t.Fatal(r.stderr)
	}
	if b, _ := os.ReadFile(out); string(b) != "BUNDLE-BYTES" {
		t.Errorf("-o file = %q", b)
	}
	if m := mode(t, out); m != 0o600 {
		t.Errorf("backup file mode %o", m)
	}
	if r = runCLI(t, home, environ, "", "admin", "backup", "--space", "notes", "-o", "-"); !strings.HasPrefix(r.stdout, "BUNDLE-BYTES") {
		t.Errorf("-o - stdout = %q", r.stdout)
	}

	// Failures leave no file behind (not even a temp file).
	before, _ := os.ReadDir(work)
	if r = runCLI(t, home, environ, "", "admin", "backup", "--space", "ghost", "-o", filepath.Join(work, "ghost.bundle")); r.code != exitNotFound {
		t.Errorf("unknown space: exit %d %q", r.code, r.stderr)
	}
	if r = runCLI(t, home, map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": "obs_wrong"}, "", "admin", "backup", "--space", "notes", "-o", filepath.Join(work, "w.bundle")); r.code != exitError {
		t.Errorf("wrong key: exit %d", r.code)
	}
	if after, _ := os.ReadDir(work); len(after) != len(before) {
		t.Errorf("a failed download left files: %v", after)
	}
	if r = runCLI(t, home, environ, "", "admin", "backup"); r.code != exitUsage {
		t.Errorf("no --space: exit %d", r.code)
	}
	if r = runCLI(t, home, environ, "", "admin", "backup", "--space", "Bad_Name"); r.code != exitUsage {
		t.Errorf("bad --space: exit %d", r.code)
	}
}
