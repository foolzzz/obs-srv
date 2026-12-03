package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A profile named "admin" saved before the name was reserved owns
// <config dir>/admin.key. (The admin key now lives in .admin.key, so the two cannot meet.) `obs-cli admin login` must not overwrite that file:
// the profile would then send the admin key to its own (main API) URL, and
// `obs-cli logout --profile admin` would delete the admin key.
func TestAdminLoginWithPreexistingProfileNamedAdmin(t *testing.T) {
	adminSrv := adminWhoamiServer(t)
	mainSrv := newFakeServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "admin.key")
	os.WriteFile(keyFile, []byte("obs_vaultkey\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("default: admin\nprofiles:\n  admin: {url: \""+mainSrv.URL+"\", api_key_file: "+keyFile+"}\n"), 0o600)

	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_adminkey\n"}, "admin", "login", "--url", adminSrv.URL, "--api-key-stdin")
	if r.code != exitOK {
		return // refusing the login is a correct outcome
	}
	if b, _ := os.ReadFile(keyFile); strings.TrimSpace(string(b)) != "obs_vaultkey" {
		t.Errorf("admin login overwrote the key file of profile \"admin\": now %q", strings.TrimSpace(string(b)))
	}
	runLogin(t, loginOpts{home: home}, "status")
	if mainSrv.last != nil {
		if got := mainSrv.last.Header.Get("Authorization"); got == "Bearer obs_adminkey" {
			t.Errorf("profile \"admin\" sent the admin key to the main API at %s", mainSrv.URL)
		}
	}
	// The other direction: forgetting the profile deletes the admin key.
	runLogin(t, loginOpts{home: home}, "logout", "--profile", "admin")
	if r, _ := runLogin(t, loginOpts{home: home}, "admin", "whoami"); r.code != exitOK {
		t.Errorf("after `logout --profile admin` the saved admin key is gone: exit %d %s", r.code, strings.TrimSpace(r.stderr))
	}
}

// On a case-insensitive file system (the macOS default) the profile "Admin"
// owns Admin.key, which is the same file as admin.key. The reservation is a
// case-sensitive string compare, so the profile login is accepted and the two
// keys overwrite each other; the profile then sends the admin key to its URL.
func TestProfileNameAdminReservationIsCaseInsensitive(t *testing.T) {
	adminSrv := adminWhoamiServer(t)
	mainSrv := whoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	if r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_vaultkey\n"}, "login", "--profile", "Admin", "--url", mainSrv.URL, "--api-key-stdin"); r.code != exitOK {
		return // refusing the name is a correct outcome
	}
	if r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_adminkey\n"}, "admin", "login", "--url", adminSrv.URL, "--api-key-stdin"); r.code != exitOK {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, "ADMIN.KEY")); err != nil {
		t.Skip("case-sensitive file system: the names do not collide here")
	}
	mainSrv.last = nil
	runLogin(t, loginOpts{home: home}, "--profile", "Admin", "status")
	if mainSrv.last == nil {
		t.Fatal("status did not reach the main server")
	}
	if got := mainSrv.last.Header.Get("Authorization"); got == "Bearer obs_adminkey" {
		t.Errorf("profile \"Admin\" sent the admin key to the main API at %s", mainSrv.URL)
	}
}

// A profile whose key file is the admin key's old file (a hand-edited config):
// `admin login` stores its key inline and leaves that file, still in use by
// the profile, alone.
func TestAdminLoginKeepsAKeyFileUsedByAProfile(t *testing.T) {
	adminSrv := adminWhoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	os.MkdirAll(dir, 0o700)
	keyFile := filepath.Join(dir, ".admin.key")
	os.WriteFile(keyFile, []byte("obs_profilekey\n"), 0o600)
	link := filepath.Join(dir, "alias.key")
	os.Symlink(keyFile, link)
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("profiles:\n  work: {url: \"http://x\", api_key_file: "+link+"}\nadmin: {url: \"http://127.0.0.1:6066\", api_key_file: "+keyFile+"}\n"), 0o600)
	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_adminkey\n"}, "admin", "login", "--url", adminSrv.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	if b, _ := os.ReadFile(keyFile); strings.TrimSpace(string(b)) != "obs_profilekey" {
		t.Errorf("the profile's key file changed: %q", b)
	}
	if got := savedAdminKey(t, dir); got != "obs_adminkey" {
		t.Errorf("saved admin key = %q", got)
	}
}

// The first-run prompt for the admin URL offers OBS_ADMIN_URL when it is set.
func TestAdminLoginPromptDefaultsToOBSAdminURL(t *testing.T) {
	adminSrv := adminLoginServer(t, false)
	r, _ := runLogin(t, loginOpts{home: t.TempDir(), tty: true, stdin: "\n\n", secret: "obs_k", environ: map[string]string{"OBS_ADMIN_URL": adminSrv.URL}}, "admin", "login")
	if r.code != exitOK || !strings.Contains(r.stdout, "Admin URL ["+adminSrv.URL+"]") {
		t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// In the admin: section an inline api_key wins over api_key_file, and an entry
// with only api_key_file (written by an earlier version) still resolves.
func TestAdminEntryKeyPrecedence(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	os.MkdirAll(dir, 0o700)
	keyFile := filepath.Join(dir, ".admin.key")
	os.WriteFile(keyFile, []byte("obs_fromfile\n"), 0o600)
	cases := []struct{ yaml, want string }{
		{"admin: {url: \"http://a\", api_key_file: " + keyFile + "}\n", "obs_fromfile"},
		{"admin: {url: \"http://a\", api_key: obs_inline}\n", "obs_inline"},
		{"admin: {url: \"http://a\", api_key: obs_inline, api_key_file: " + keyFile + "}\n", "obs_inline"},
	}
	for _, c := range cases {
		os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(c.yaml), 0o600)
		e := &env{getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		}}
		_, key, err := e.resolveAdmin(context.Background())
		if err != nil || key != c.want {
			t.Errorf("%s: key %q err %v, want %q", c.yaml, key, err, c.want)
		}
	}
}
