package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/pkg/api"
)

const (
	defaultServerURL   = "http://127.0.0.1:8080"
	defaultProfileName = "default"
	loginTimeout       = 15 * time.Second
	maxKeyBytes        = 4096
)

// profileNameRE keeps a config entry name usable as a file name.
var profileNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// exitErr is an error that prints msg (when set) and exits with code.
type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func (e *env) tty() bool { return e.isTTY != nil && e.isTTY() }

// line reads one line from stdin, shared by all prompts.
func (e *env) line() (string, error) {
	if e.in == nil {
		e.in = bufio.NewReader(e.stdin)
	}
	s, err := e.in.ReadString('\n')
	if err != nil && (err != io.EOF || s == "") {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// firstRun handles a command that needs a server when nothing is
// configured: it offers the login flow on a terminal and never prompts
// otherwise.
func (e *env) firstRun(ctx context.Context, g *globalFlags) (connection, error) {
	if !e.tty() {
		return connection{}, &exitErr{exitUsage, `no API key configured; run "obs-cli login" (or set OBS_URL and OBS_API_KEY)`}
	}
	fmt.Fprintln(e.stdout, "No API key configured.")
	fmt.Fprint(e.stdout, "Set it up now? [Y/n] ")
	ans, err := e.line()
	if err != nil {
		return connection{}, &exitErr{exitUsage, "no API key configured"}
	}
	if a := strings.ToLower(ans); a != "" && a != "y" && a != "yes" {
		return connection{}, &exitErr{exitUsage, ""}
	}
	if err := e.login(ctx, g, false); err != nil {
		return connection{}, err
	}
	return e.resolveConnection(ctx, g)
}

func setupLogin(fs *flag.FlagSet) runFunc {
	keyStdin := fs.Bool("api-key-stdin", false, "read the API key from stdin")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		return c.env.login(ctx, c.g, *keyStdin)
	}
}

func setupLogout(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		return c.env.logout(c.g)
	}
}

// login asks for (or takes) the URL and API key, checks them with whoami and
// only then writes the config entry with the key inline (api_key).
func (e *env) login(ctx context.Context, g *globalFlags, keyStdin bool) error {
	profile := g.profile
	if profile == "" {
		profile = defaultProfileName
	}
	if !profileNameRE.MatchString(profile) {
		return usageErrorf("invalid profile name %q (letters, digits, '.', '_' and '-')", profile)
	}
	if strings.EqualFold(profile, "admin") { // keep the name free for the admin key, also on case-insensitive file systems
		return usageErrorf("the profile name \"admin\" is reserved for the admin key; pick another name")
	}
	prompts := !keyStdin
	if prompts && !e.tty() {
		return usageErrorf("login needs a terminal; in scripts use --url URL --api-key-stdin")
	}

	doc, err := e.loadConfigDoc()
	if err != nil {
		return err
	}
	profiles := docProfiles(doc)
	if _, exists := profiles[profile]; exists && prompts {
		fmt.Fprintf(e.stdout, "Profile %q is already configured. Overwrite? [y/N] ", profile)
		ans, _ := e.line()
		if a := strings.ToLower(ans); a != "y" && a != "yes" {
			return &exitErr{exitError, "aborted, nothing changed"}
		}
	}

	rawURL := g.url
	if rawURL == "" && keyStdin {
		rawURL = e.getenv("OBS_URL")
		if rawURL == "" {
			return usageErrorf("--url is required with --api-key-stdin")
		}
	}
	if rawURL == "" {
		fmt.Fprintf(e.stdout, "obs-srv URL [%s]: ", defaultServerURL)
		if rawURL, err = e.line(); err != nil {
			return fmt.Errorf("read URL: %w", err)
		}
		if rawURL == "" {
			rawURL = defaultServerURL
		}
	}
	serverURL, err := cleanServerURL(rawURL)
	if err != nil {
		return err
	}

	var key string
	if keyStdin {
		b, err := io.ReadAll(io.LimitReader(e.stdin, maxKeyBytes+1))
		if err != nil {
			return fmt.Errorf("read API key from stdin: %w", err)
		}
		key = strings.TrimSpace(string(b))
	} else {
		if e.readSecret == nil {
			return usageErrorf("login needs a terminal")
		}
		fmt.Fprint(e.stdout, "API key (obs_...): ")
		key, err = e.readSecret()
		fmt.Fprintln(e.stdout)
		if err != nil {
			return fmt.Errorf("read API key: %w", err)
		}
		key = strings.TrimSpace(key)
	}
	if key == "" || len(key) > maxKeyBytes || strings.ContainsAny(key, " \t\r\n") {
		return usageErrorf("the API key is empty, too long or contains whitespace")
	}

	vctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	who, err := (&api.Client{BaseURL: serverURL, Token: key}).Whoami(vctx)
	if err != nil {
		var ae *api.Error
		switch {
		case errors.As(err, &ae) && ae.Code == api.CodeUnauthorized:
			return &exitErr{exitUsage, "the API key was rejected by " + serverURL + "; nothing was saved"}
		case errors.As(err, &ae):
			return fmt.Errorf("%s answered: %w (nothing was saved)", serverURL, err)
		}
		return fmt.Errorf("cannot reach %s: %w (nothing was saved)", serverURL, err)
	}

	fmt.Fprintf(e.stdout, "Connected: user=%s, key=%s\n", who.User, who.Key)
	if len(who.Vaults) > 0 {
		fmt.Fprintln(e.stdout, "Vaults:")
		w := 0
		for _, s := range who.Vaults {
			w = max(w, len(s.Name))
		}
		for _, s := range who.Vaults {
			fmt.Fprintf(e.stdout, "  %-*s  %s\n", w, s.Name, s.Description)
		}
	}

	// The key goes into the entry itself. Other keys of the entry (vault, ...)
	// stay; any former way of giving the key is replaced.
	entry, _ := profiles[profile].(map[string]any)
	oldKeyFile := entryKeyFile(e, entry)
	profiles[profile] = withInlineKey(entry, serverURL, key)
	setDocProfiles(doc, profiles)
	if d, _ := doc["default"].(string); d == "" {
		doc["default"] = profile
	}
	cfgBytes, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := writeFilesAtomic(e.configDir(), fileWrite{e.configPath(), cfgBytes}); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	fmt.Fprintf(e.stdout, "Saved to %s\n", e.configPath())
	e.removeSupersededKeyFile(oldKeyFile)
	return nil
}

// credentialKeys are the config keys that give an entry its API key.
var credentialKeys = []string{"api_key", "api_key_file", "api_key_cmd", "token", "token_file", "token_cmd"}

// withInlineKey returns a copy of entry with url and api_key set and every
// other way of giving the key dropped; unrelated keys are kept.
func withInlineKey(entry map[string]any, serverURL, key string) map[string]any {
	out := make(map[string]any, len(entry)+2)
	for k, v := range entry {
		out[k] = v
	}
	for _, k := range credentialKeys {
		delete(out, k)
	}
	out["url"] = serverURL
	out["api_key"] = key
	return out
}

// entryKeyFile is the key file an entry points at, with ~ expanded, or "".
func entryKeyFile(e *env, entry map[string]any) string {
	for _, k := range []string{"api_key_file", "token_file"} {
		if s, _ := entry[k].(string); s != "" {
			return e.expandHome(s)
		}
	}
	return ""
}

// removeSupersededKeyFile deletes the key file an entry used before a login
// moved the key into the config, if it is a .key file directly in the config
// directory and no remaining profile still uses it. Best effort: the new
// config is already saved, so a failure only leaves a stale file and a warning.
func (e *env) removeSupersededKeyFile(path string) {
	if path == "" || !e.ownsKeyFile(path) || e.profileUsingFile(path) != "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(e.stderr, "warning: could not remove the old key file %s: %v\n", path, err)
		return
	}
	fmt.Fprintf(e.stdout, "Removed %s\n", path)
}

// logout removes a config entry and, when it points at a .key file inside the
// obs-cli config directory, that file. Key files elsewhere are left alone.
func (e *env) logout(g *globalFlags) error {
	doc, err := e.loadConfigDoc()
	if err != nil {
		return err
	}
	profiles := docProfiles(doc)
	profile := g.profile
	if profile == "" {
		profile, _ = doc["default"].(string)
	}
	if profile == "" {
		profile = defaultProfileName
	}
	entry, ok := profiles[profile].(map[string]any)
	if !ok {
		if _, exists := profiles[profile]; !exists {
			return &exitErr{exitNotFound, fmt.Sprintf("profile %q not found in %s", profile, e.configPath())}
		}
	}
	keyFile := entryKeyFile(e, entry)
	delete(profiles, profile)
	setDocProfiles(doc, profiles)
	if d, _ := doc["default"].(string); d == profile {
		delete(doc, "default")
	}
	cfgBytes, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := writeFilesAtomic(e.configDir(), fileWrite{e.configPath(), cfgBytes}); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	fmt.Fprintf(e.stdout, "Removed profile %q from %s\n", profile, e.configPath())
	if keyFile != "" && e.ownsKeyFile(keyFile) {
		if err := os.Remove(keyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove key file: %w", err)
		}
		fmt.Fprintf(e.stdout, "Removed %s\n", keyFile)
	}
	return nil
}

// ownsKeyFile is true for a regular .key file directly inside the config dir.
func (e *env) ownsKeyFile(p string) bool {
	p = filepath.Clean(p)
	if filepath.Dir(p) != filepath.Clean(e.configDir()) || filepath.Ext(p) != ".key" {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

func cleanServerURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", usageErrorf("invalid server URL %q (expected http://host:port or https://host)", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// loadConfigDoc reads the config file as a generic map so that unrelated
// keys and entries survive a rewrite.
func (e *env) loadConfigDoc() (map[string]any, error) {
	doc := map[string]any{}
	data, err := os.ReadFile(e.configPath())
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", e.configPath(), err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// docProfiles returns the profiles of a raw config document. A config written
// before profiles had that name keeps them under "vaults".
func docProfiles(doc map[string]any) map[string]any {
	if v, ok := doc["profiles"].(map[string]any); ok {
		return v
	}
	if v, ok := doc["vaults"].(map[string]any); ok {
		return v
	}
	return map[string]any{}
}

// setDocProfiles stores profiles under "profiles". When they were read from
// the former "vaults" key, that key is dropped so the entries are not kept twice.
func setDocProfiles(doc map[string]any, profiles map[string]any) {
	if _, ok := doc["profiles"]; !ok {
		delete(doc, "vaults")
	}
	doc["profiles"] = profiles
}

type fileWrite struct {
	path string
	data []byte
}

// writeFilesAtomic writes every file (mode 0600, dir 0700 if created) to a
// temporary file first and renames them into place only when all were staged.
func writeFilesAtomic(dir string, files ...fileWrite) (err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmps := make([]string, 0, len(files))
	defer func() {
		if err != nil {
			for _, t := range tmps {
				os.Remove(t)
			}
		}
	}()
	for _, f := range files {
		tmp, terr := os.CreateTemp(dir, ".obs-cli-*.tmp")
		if terr != nil {
			return terr
		}
		tmps = append(tmps, tmp.Name())
		_, werr := tmp.Write(f.data)
		cerr := tmp.Close()
		if werr != nil {
			return werr
		}
		if cerr != nil {
			return cerr
		}
		if err := os.Chmod(tmp.Name(), 0o600); err != nil {
			return err
		}
	}
	for i, f := range files {
		if err := os.Rename(tmps[i], f.path); err != nil {
			return err
		}
	}
	return nil
}
