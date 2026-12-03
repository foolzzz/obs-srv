package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/pkg/api"
)

type loginOpts struct {
	home, xdg string
	environ   map[string]string
	stdin     string
	tty       bool
	secret    string
	secrets   []string // successive no-echo reads; secret serves any read after them
}

// runLogin runs the CLI in-process with HOME and XDG_CONFIG_HOME in temp dirs
// and an injectable terminal. The bool reports whether the no-echo reader ran.
func runLogin(t *testing.T, o loginOpts, args ...string) (result, *bool) {
	t.Helper()
	var out, errb bytes.Buffer
	secretAsked := new(bool)
	e := &env{
		stdin:  strings.NewReader(o.stdin),
		stdout: &out,
		stderr: &errb,
		getenv: func(k string) string {
			switch k {
			case "HOME":
				return o.home
			case "XDG_CONFIG_HOME":
				return o.xdg
			}
			return o.environ[k]
		},
		isTTY: func() bool { return o.tty },
		readSecret: func() (string, error) {
			*secretAsked = true
			if len(o.secrets) > 0 {
				s := o.secrets[0]
				o.secrets = o.secrets[1:]
				return s, nil
			}
			return o.secret, nil
		},
	}
	code := run(context.Background(), e, args)
	return result{code, out.String(), errb.String()}, secretAsked
}

func whoamiServer(t *testing.T) *fakeServer {
	t.Helper()
	f := newFakeServer(t)
	f.responses[api.PathWhoami] = api.WhoamiResponse{
		User: "alice", Key: "laptop",
		Vaults: []api.VaultGrant{{Name: "default", Description: "everything"}, {Name: "work", Description: "job notes"}},
	}
	return f
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestLoginInteractive(t *testing.T) {
	f := whoamiServer(t)
	home, xdg := t.TempDir(), filepath.Join(t.TempDir(), "xdg")
	r, asked := runLogin(t, loginOpts{home: home, xdg: xdg, tty: true, stdin: f.URL + "\n", secret: "obs_secret"}, "login")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if !*asked {
		t.Error("key was not read through the no-echo reader")
	}
	for _, want := range []string{"Connected: user=alice, key=laptop", "default  everything", "work     job notes", "Saved to " + filepath.Join(xdg, "obs-cli", "config.yaml")} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout+r.stderr, "obs_secret") {
		t.Error("key was printed")
	}
	if got := f.last.Header.Get("Authorization"); got != "Bearer obs_secret" {
		t.Errorf("Authorization = %q", got)
	}
	dir := filepath.Join(xdg, "obs-cli")
	if got := savedProfileKey(t, dir, "default"); got != "obs_secret" {
		t.Errorf("saved api_key = %q", got)
	}
	if m := mode(t, filepath.Join(dir, "config.yaml")); m != 0o600 {
		t.Errorf("config mode %o", m)
	}
	if m := mode(t, dir); m != 0o700 {
		t.Errorf("dir mode %o", m)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("leftover files in config dir: %v", ents)
	}
	// The saved config is usable.
	r2, _ := runLogin(t, loginOpts{home: home, xdg: xdg}, "whoami")
	if r2.code != exitOK {
		t.Fatalf("whoami with saved config: exit %d: %s", r2.code, r2.stderr)
	}
}

func TestLoginRejectedKeyWritesNothing(t *testing.T) {
	f := newFakeServer(t)
	f.status, f.errBody = 401, `{"error":{"code":"unauthorized","message":"bad key"}}`
	home := t.TempDir()
	r, _ := runLogin(t, loginOpts{home: home, tty: true, stdin: f.URL + "\n", secret: "obs_bad"}, "login")
	if r.code != exitUsage || !strings.Contains(r.stderr, "the API key was rejected") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Errorf("config dir was created: %v", err)
	}
}

func TestLoginUnreachableWritesNothing(t *testing.T) {
	f := newFakeServer(t)
	url := f.URL
	f.Close()
	home := t.TempDir()
	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_k\n"}, "login", "--url", url, "--api-key-stdin")
	if r.code != exitError || !strings.Contains(r.stderr, "cannot reach") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Errorf("config dir was created: %v", err)
	}
}

func TestLoginAPIKeyStdin(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	r, asked := runLogin(t, loginOpts{home: home, stdin: "obs_piped\n"}, "login", "--url", f.URL+"/", "--api-key-stdin", "--profile", "work")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if *asked || strings.Contains(r.stdout, "URL [") || strings.Contains(r.stdout, "API key (") {
		t.Errorf("prompted: %q", r.stdout)
	}
	dir := filepath.Join(home, ".config", "obs-cli")
	cfg, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	for _, want := range []string{"default: work", "url: " + f.URL + "\n", "api_key: obs_piped"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "work.key")); !os.IsNotExist(err) {
		t.Error("a key file was created")
	}
	if m := mode(t, filepath.Join(dir, "config.yaml")); m != 0o600 {
		t.Errorf("config mode %o", m)
	}
}

func TestLoginNeedsTerminalOrStdinFlag(t *testing.T) {
	r, _ := runLogin(t, loginOpts{home: t.TempDir()}, "login")
	if r.code != exitUsage || !strings.Contains(r.stderr, "--api-key-stdin") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	r, _ = runLogin(t, loginOpts{home: t.TempDir(), stdin: "k"}, "login", "--api-key-stdin")
	if r.code != exitUsage || !strings.Contains(r.stderr, "--url") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
}

func TestLoginOverwriteAndKeepsOtherEntries(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	writeConfig(t, home, "default: other\nextra: keep\nprofiles:\n  other: {url: \"http://o\", token: t}\n  default: {url: \"http://old\", token: old}\n")
	cfgPath := filepath.Join(home, ".config", "obs-cli", "config.yaml")

	// Declined: nothing changes.
	before, _ := os.ReadFile(cfgPath)
	r, _ := runLogin(t, loginOpts{home: home, tty: true, stdin: "n\n" + f.URL + "\n", secret: "obs_new"}, "login")
	if r.code != exitError {
		t.Fatalf("declined overwrite: exit %d", r.code)
	}
	if after, _ := os.ReadFile(cfgPath); !bytes.Equal(before, after) {
		t.Errorf("config changed after declining:\n%s", after)
	}

	// Confirmed on a terminal (the confirmation comes before the URL prompt).
	r, _ = runLogin(t, loginOpts{home: home, tty: true, stdin: "y\n" + f.URL + "\n", secret: "obs_new"}, "login")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	cfg, _ := os.ReadFile(cfgPath)
	for _, want := range []string{"default: other", "extra: keep", "http://o", "api_key: obs_new"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(string(cfg), "http://old") || strings.Contains(string(cfg), "token: old") {
		t.Errorf("old entry survived:\n%s", cfg)
	}

	// --api-key-stdin overwrites without asking.
	r, _ = runLogin(t, loginOpts{home: home, stdin: "obs_third\n"}, "login", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := savedProfileKey(t, filepath.Join(home, ".config", "obs-cli"), "default"); got != "obs_third" {
		t.Errorf("api_key = %q", got)
	}
}

// savedProfileKey reads the inline api_key of a profile entry from the config file.
func savedProfileKey(t *testing.T, dir, profile string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Profiles map[string]map[string]any `yaml:"profiles"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	s, _ := doc.Profiles[profile]["api_key"].(string)
	return s
}

// Re-login over an entry that points at a key file written by an earlier
// version stores the key inline, deletes that file and keeps the entry's
// other keys; a key file elsewhere, or still used by another profile, stays.
func TestLoginOverOldKeyFileEntryRemovesTheFile(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	os.MkdirAll(dir, 0o700)
	old := filepath.Join(dir, "default.key")
	shared := filepath.Join(dir, "shared.key")
	outside := filepath.Join(home, "elsewhere.key")
	for _, p := range []string{old, shared, outside} {
		os.WriteFile(p, []byte("obs_old\n"), 0o600)
	}
	writeConfig(t, home, "default: default\nprofiles:\n  default: {url: \"http://old\", api_key_file: "+old+", vault: work}\n"+
		"  uses-shared: {url: \"http://s\", api_key_file: "+shared+"}\n  s2: {url: \"http://s2\", token_file: "+shared+"}\n  ext: {url: \"http://e\", api_key_file: "+outside+"}\n")

	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_new\n"}, "login", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old key file still exists")
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	for _, want := range []string{"api_key: obs_new", "vault: work", "http://s2", "http://e"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(string(cfg), old) {
		t.Errorf("config still points at the old key file:\n%s", cfg)
	}
	if m := mode(t, filepath.Join(dir, "config.yaml")); m != 0o600 {
		t.Errorf("config mode %o", m)
	}
	// Another profile's file is not touched, and a login over it keeps it.
	r, _ = runLogin(t, loginOpts{home: home, stdin: "obs_new2\n"}, "login", "--profile", "uses-shared", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Error("a key file still used by another profile was removed")
	}
	r, _ = runLogin(t, loginOpts{home: home, stdin: "obs_new3\n"}, "login", "--profile", "ext", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a key file outside the config dir was removed")
	}
	if strings.Contains(r.stdout+r.stderr, "obs_new") {
		t.Error("a key was printed")
	}
}

// Entries written by earlier versions (key file, command, old names) still resolve.
func TestOldKeyFileEntriesStillResolve(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "a.key"), []byte("obs_a\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "b.key"), []byte("obs_b\n"), 0o600)
	writeConfig(t, home, "default: a\nprofiles:\n  a: {url: \""+f.URL+"\", api_key_file: "+filepath.Join(dir, "a.key")+"}\n"+
		"vaults: {}\n")
	if r, _ := runLogin(t, loginOpts{home: home}, "whoami"); r.code != exitOK {
		t.Fatalf("api_key_file: exit %d %s", r.code, r.stderr)
	}
	if got := f.last.Header.Get("Authorization"); got != "Bearer obs_a" {
		t.Errorf("Authorization = %q", got)
	}
	writeConfig(t, home, "default: b\nvaults:\n  b: {url: \""+f.URL+"\", token_file: "+filepath.Join(dir, "b.key")+"}\n")
	if r, _ := runLogin(t, loginOpts{home: home}, "whoami"); r.code != exitOK {
		t.Fatalf("token_file: exit %d %s", r.code, r.stderr)
	}
	if got := f.last.Header.Get("Authorization"); got != "Bearer obs_b" {
		t.Errorf("Authorization = %q", got)
	}
}

// login and logout read a config that keeps its entries under the former
// vaults: key and write them back under profiles:, keeping every entry.
func TestLoginAndLogoutMigrateFormerVaultsKey(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	writeConfig(t, home, "default: other\nvaults:\n  other: {url: \"http://o\", api_key: o}\n  gone: {url: \"http://g\", api_key: g}\n")
	cfgPath := filepath.Join(home, ".config", "obs-cli", "config.yaml")

	r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_w\n"}, "login", "--profile", "work", "--url", f.URL, "--api-key-stdin")
	if r.code != exitOK {
		t.Fatalf("login: exit %d %s", r.code, r.stderr)
	}
	var doc struct {
		Default  string                    `yaml:"default"`
		Profiles map[string]map[string]any `yaml:"profiles"`
		Vaults   map[string]any            `yaml:"vaults"`
	}
	b, _ := os.ReadFile(cfgPath)
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Default != "other" || len(doc.Profiles) != 3 || doc.Profiles["other"]["url"] != "http://o" || doc.Profiles["work"] == nil || doc.Vaults != nil {
		t.Fatalf("config after login:\n%s", b)
	}

	writeConfig(t, home, "default: other\nvaults:\n  other: {url: \"http://o\", api_key: o}\n  gone: {url: \"http://g\", api_key: g}\n")
	if r, _ := runLogin(t, loginOpts{home: home}, "logout", "--profile", "gone"); r.code != exitOK {
		t.Fatalf("logout: exit %d %s", r.code, r.stderr)
	}
	b, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(b), "profiles:") || strings.Contains(string(b), "vaults:") || strings.Contains(string(b), "http://g") || !strings.Contains(string(b), "http://o") {
		t.Fatalf("config after logout:\n%s", b)
	}
}

func TestLogout(t *testing.T) {
	f := whoamiServer(t)
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "obs-cli")
	outside := filepath.Join(home, "elsewhere.key")
	os.WriteFile(outside, []byte("x"), 0o600)
	for _, v := range []string{"a", "b"} {
		r, _ := runLogin(t, loginOpts{home: home, stdin: "obs_" + v + "\n"}, "login", "--profile", v, "--url", f.URL, "--api-key-stdin")
		if r.code != exitOK {
			t.Fatal(r.stderr)
		}
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	cur, _ := os.ReadFile(cfgPath)
	os.WriteFile(filepath.Join(dir, "old.key"), []byte("obs_old\n"), 0o600)
	os.WriteFile(cfgPath, append(cur, []byte("    ext: {url: \"http://e\", api_key_file: "+outside+"}\n    old: {url: \"http://o\", api_key_file: "+filepath.Join(dir, "old.key")+"}\n")...), 0o600)

	r, _ := runLogin(t, loginOpts{home: home}, "logout", "--profile", "a")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	cfg, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(cfg), "obs_a") || !strings.Contains(string(cfg), "obs_b") || strings.Contains(string(cfg), "default: a") {
		t.Errorf("config after logout:\n%s", cfg)
	}

	// An old entry with a key file made by login: the file goes with it.
	r, _ = runLogin(t, loginOpts{home: home}, "logout", "--profile", "old")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.key")); !os.IsNotExist(err) {
		t.Error("old.key still exists")
	}

	// A key file outside the config dir is never deleted.
	r, _ = runLogin(t, loginOpts{home: home}, "logout", "--profile", "ext")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("key file outside the config dir was deleted")
	}

	r, _ = runLogin(t, loginOpts{home: home}, "logout", "--profile", "nope")
	if r.code != exitNotFound {
		t.Errorf("unknown profile: exit %d", r.code)
	}
}

func TestFirstRunNonTTY(t *testing.T) {
	r, asked := runLogin(t, loginOpts{home: t.TempDir(), stdin: "yes\n"}, "lint")
	want := `error: no API key configured; run "obs-cli login" (or set OBS_URL and OBS_API_KEY)`
	if r.code != exitUsage || strings.TrimSpace(r.stderr) != want || r.stdout != "" || *asked {
		t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	// A URL without a key reports the same.
	r, _ = runLogin(t, loginOpts{home: t.TempDir(), environ: map[string]string{"OBS_URL": "http://x"}}, "lint")
	if r.code != exitUsage || !strings.Contains(r.stderr, "no API key configured") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
}

func TestFirstRunTTY(t *testing.T) {
	f := whoamiServer(t)
	f.responses[api.PathLint] = api.LintResponse{}
	r, _ := runLogin(t, loginOpts{home: t.TempDir(), tty: true, stdin: "\n" + f.URL + "\n", secret: "obs_first"}, "lint")
	if r.code != exitOK {
		t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	for _, want := range []string{"No API key configured.", "Set it up now? [Y/n]", "Saved to"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	if f.last.URL.Path != api.PathLint || f.last.Header.Get("Authorization") != "Bearer obs_first" {
		t.Errorf("original command did not run with the new key: %s %q", f.last.URL.Path, f.last.Header.Get("Authorization"))
	}

	r, _ = runLogin(t, loginOpts{home: t.TempDir(), tty: true, stdin: "n\n"}, "lint")
	if r.code != exitUsage {
		t.Errorf("declined: exit %d", r.code)
	}
}

func TestNoFirstRunForHelpAndLocalCommands(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"help"}, {"lint", "--help"}, {"logout"}} {
		r, _ := runLogin(t, loginOpts{home: t.TempDir(), tty: true}, args...)
		if strings.Contains(r.stdout+r.stderr, "No API key configured") || strings.Contains(r.stdout, "Set it up") {
			t.Errorf("%v triggered the first-run prompt: %q %q", args, r.stdout, r.stderr)
		}
	}
}

func TestAPIKeyEnvAndOldNames(t *testing.T) {
	f := newFakeServer(t)
	home := t.TempDir()
	auth := func(environ map[string]string, args ...string) string {
		t.Helper()
		f.last = nil
		r, _ := runLogin(t, loginOpts{home: home, environ: environ}, args...)
		if r.code != exitOK || f.last == nil {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		return f.last.Header.Get("Authorization")
	}
	with := func(kv ...string) map[string]string {
		m := map[string]string{"OBS_URL": f.URL}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	if got := auth(with("OBS_API_KEY", "new"), "lint"); got != "Bearer new" {
		t.Errorf("OBS_API_KEY: %q", got)
	}
	if got := auth(with("OBS_TOKEN", "old"), "lint"); got != "Bearer old" {
		t.Errorf("OBS_TOKEN fallback: %q", got)
	}
	both := with("OBS_API_KEY", "new", "OBS_TOKEN", "old")
	if got := auth(both, "lint"); got != "Bearer new" {
		t.Errorf("both set: %q", got)
	}
	if got := auth(with(), "lint", "--api-key", "flag"); got != "Bearer flag" {
		t.Errorf("--api-key: %q", got)
	}
	if got := auth(both, "lint", "--token", "flag-old"); got != "Bearer flag-old" {
		t.Errorf("--token alias: %q", got)
	}

	os.WriteFile(filepath.Join(home, "k.txt"), []byte("k1\n"), 0o600)
	for name, entry := range map[string]string{
		"api_key":      "api_key: k1",
		"api_key_file": "api_key_file: " + filepath.Join(home, "k.txt"),
		"token":        "token: k1",
		"token_file":   "token_file: " + filepath.Join(home, "k.txt"),
	} {
		writeConfig(t, home, "default: v\nprofiles:\n  v:\n    url: "+f.URL+"\n    "+entry+"\n")
		if got := auth(nil, "lint"); got != "Bearer k1" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestMixedOldAndNewEntryKeys(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, home, "default: v\nprofiles:\n  v:\n    url: http://x\n    api_key: a\n    token_file: /x\n")
	r, _ := runLogin(t, loginOpts{home: home}, "lint")
	if r.code != exitUsage || !strings.Contains(r.stderr, "api_key") || !strings.Contains(r.stderr, "token_file") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
}
