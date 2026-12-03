package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// errAdminNotConfigured means neither the environment nor the config file
// holds an admin key.
var errAdminNotConfigured = errors.New("no admin key configured")

// resolveAdmin returns the admin interface address and key. Each comes from
// OBS_ADMIN_URL / OBS_ADMIN_KEY / OBS_ADMIN_KEY_FILE first, then from the
// `admin:` entry of the config file; the address falls back to the default.
func (e *env) resolveAdmin(ctx context.Context) (adminURL, key string, err error) {
	adminURL = strings.TrimSpace(e.getenv("OBS_ADMIN_URL"))
	key = strings.TrimSpace(e.getenv("OBS_ADMIN_KEY"))
	if key == "" {
		if f := e.getenv("OBS_ADMIN_KEY_FILE"); f != "" {
			data, rerr := os.ReadFile(e.expandHome(f))
			if rerr != nil {
				return "", "", fmt.Errorf("read OBS_ADMIN_KEY_FILE: %w", rerr)
			}
			if key = strings.TrimSpace(string(data)); key == "" {
				return "", "", usageErrorf("OBS_ADMIN_KEY_FILE %s is empty", f)
			}
		}
	}
	if adminURL == "" || key == "" {
		cfg, cerr := e.loadConfig()
		if cerr != nil {
			return "", "", cerr
		}
		if adminURL == "" {
			adminURL = cfg.Admin.URL
		}
		if key == "" && strings.TrimSpace(cfg.Admin.APIKey) != "" {
			key = strings.TrimSpace(cfg.Admin.APIKey)
		} else if key == "" && cfg.Admin.APIKeyFile != "" {
			data, rerr := os.ReadFile(e.expandHome(cfg.Admin.APIKeyFile))
			if rerr != nil {
				return "", "", fmt.Errorf("read the admin key file %s: %w", cfg.Admin.APIKeyFile, rerr)
			}
			key = strings.TrimSpace(string(data))
		}
	}
	if adminURL == "" {
		adminURL = defaultAdminURL
	}
	if key == "" {
		return "", "", errAdminNotConfigured
	}
	return adminURL, key, nil
}

// adminFirstRun handles an admin command when no admin key is configured: it
// offers the login flow on a terminal and never prompts otherwise.
func (e *env) adminFirstRun(ctx context.Context) (string, string, error) {
	if !e.tty() {
		return "", "", &exitErr{exitUsage, `not logged in to the admin interface; run "obs-cli admin login" (or set OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE). A new server has the account admin with a random initial password in the file initial-admin-password in its data directory (the first login asks for a new one); an admin key comes from "obs-srv admin-key gen --name NAME" on the server`}
	}
	fmt.Fprintln(e.stdout, "Not logged in to the admin interface.")
	fmt.Fprint(e.stdout, "Run `obs-cli admin login` now? [Y/n] ")
	ans, err := e.line()
	if err != nil {
		return "", "", &exitErr{exitUsage, "no admin key configured"}
	}
	if a := strings.ToLower(ans); a != "" && a != "y" && a != "yes" {
		return "", "", &exitErr{exitUsage, ""}
	}
	if err := e.adminLogin(ctx, adminLoginOpts{}); err != nil {
		return "", "", err
	}
	return e.resolveAdmin(ctx)
}

func setupAdminLogin(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	urlFlag := fs.String("url", "", "admin interface URL (default "+defaultAdminURL+")")
	keyStdin := fs.Bool("api-key-stdin", false, "read an admin key from stdin and save it instead of logging in with an account")
	pwStdin := fs.Bool("password-stdin", false, "read the account password from stdin (for scripts)")
	name := fs.String("name", "", "account name for --password-stdin (default "+defaultAdminAccount+")")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		if *keyStdin && *pwStdin {
			return usageErrorf("use either --api-key-stdin or --password-stdin")
		}
		if *name != "" && !*pwStdin {
			return usageErrorf("--name goes with --password-stdin; the interactive login asks for it")
		}
		return c.env.adminLogin(ctx, adminLoginOpts{url: *urlFlag, keyStdin: *keyStdin, passwordStdin: *pwStdin, name: *name})
	}
}

func setupAdminLogout(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		return c.env.adminLogout()
	}
}

const defaultAdminAccount = "admin"

type adminLoginOpts struct {
	url           string
	keyStdin      bool // save an admin key read from stdin
	passwordStdin bool // log in with the account password read from stdin
	name          string
	replace       bool // overwrite a saved login without asking (a session that ran out)
}

// adminLogin logs in to the admin interface and saves what it got, together
// with the address, or nothing at all. By default it asks for an account name
// and password, exchanges them for a session token, and, if the server says
// the password must change, asks for a new one and logs in again with it.
// --api-key-stdin saves an admin key instead; --password-stdin is the
// account login for scripts.
func (e *env) adminLogin(ctx context.Context, o adminLoginOpts) error {
	stdinMode := o.keyStdin || o.passwordStdin
	prompts := !stdinMode
	if prompts && !e.tty() {
		return usageErrorf("login needs a terminal; in scripts use --url URL --password-stdin [--name NAME] or --api-key-stdin")
	}
	doc, err := e.loadConfigDoc()
	if err != nil {
		return err
	}
	if _, exists := doc["admin"]; exists && prompts && !o.replace {
		fmt.Fprint(e.stdout, "An admin login is already saved. Overwrite? [y/N] ")
		ans, _ := e.line()
		if a := strings.ToLower(ans); a != "y" && a != "yes" {
			return &exitErr{exitError, "aborted, nothing changed"}
		}
	}
	rawURL := o.url
	if rawURL == "" && stdinMode {
		if rawURL = strings.TrimSpace(e.getenv("OBS_ADMIN_URL")); rawURL == "" {
			rawURL = defaultAdminURL
		}
	}
	if rawURL == "" {
		def := strings.TrimSpace(e.getenv("OBS_ADMIN_URL")) // what the user already points at
		if def == "" {
			def = defaultAdminURL
		}
		fmt.Fprintf(e.stdout, "Admin URL [%s]: ", def)
		if rawURL, err = e.line(); err != nil {
			return fmt.Errorf("read URL: %w", err)
		}
		if rawURL == "" {
			rawURL = def
		}
	}
	adminURL, err := cleanServerURL(rawURL)
	if err != nil {
		return err
	}
	if err := checkAdminURL(adminURL); err != nil { // before the key or password goes anywhere
		return err
	}

	var secret string // the admin key, or the session token
	if o.keyStdin {
		b, err := io.ReadAll(io.LimitReader(e.stdin, maxKeyBytes+1))
		if err != nil {
			return fmt.Errorf("read the admin key from stdin: %w", err)
		}
		secret = strings.TrimSpace(string(b))
		if secret == "" || len(secret) > maxKeyBytes || strings.ContainsAny(secret, " \t\r\n") {
			return usageErrorf("the admin key is empty, too long or contains whitespace")
		}
	} else if secret, err = e.accountLogin(ctx, adminURL, o); err != nil {
		return err
	}

	vctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	who, err := (&api.AdminClient{BaseURL: adminURL, Token: secret}).Whoami(vctx)
	if err != nil {
		return adminConnectError(err, adminURL, "the admin key")
	}
	if who.Account != "" {
		fmt.Fprintf(e.stdout, "Connected: account=%s, session expires %s\n", who.Account, fmtSessionTime(who.Expires))
	} else {
		exp := "never"
		if who.Expires != nil {
			exp = who.Expires.UTC().Format(time.DateOnly)
		}
		fmt.Fprintf(e.stdout, "Connected: admin key=%s, expires %s\n", who.Key, exp)
	}

	oldEntry, _ := doc["admin"].(map[string]any)
	oldKeyFile := entryKeyFile(e, oldEntry)
	doc["admin"] = withInlineKey(oldEntry, adminURL, secret)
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

// adminConnectError explains a failed call made while logging in.
func adminConnectError(err error, adminURL, what string) error {
	var ae *api.Error
	switch {
	case errors.As(err, &ae) && ae.Code == api.CodeUnauthorized:
		return &exitErr{exitUsage, what + " was rejected by " + adminURL + "; nothing was saved"}
	case errors.As(err, &ae) && ae.Code == api.CodeRateLimited:
		return &exitErr{exitError, adminURL + " is blocking this address after failed attempts; try again in a few minutes (nothing was saved). An admin key still works from a blocked address: --api-key-stdin"}
	case errors.As(err, &ae):
		return fmt.Errorf("%s answered: %w (nothing was saved)", adminURL, err)
	}
	return fmt.Errorf("cannot reach %s: %w (nothing was saved; is the admin port published or port-forwarded?)", adminURL, err)
}

func fmtSessionTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04 MST")
}

// accountLogin logs in with an account name and password (typed, or the
// password from stdin) and returns the session token. If the account must
// change its password it asks for a new one (twice), changes it and logs in
// again with it.
func (e *env) accountLogin(ctx context.Context, adminURL string, o adminLoginOpts) (string, error) {
	name := o.name
	var pw string
	if o.passwordStdin {
		if name == "" {
			name = defaultAdminAccount
		}
		b, err := io.ReadAll(io.LimitReader(e.stdin, maxKeyBytes+1))
		if err != nil {
			return "", fmt.Errorf("read the password from stdin: %w", err)
		}
		pw = strings.TrimRight(strings.SplitN(string(b), "\n", 2)[0], "\r")
	} else {
		if e.readSecret == nil {
			return "", usageErrorf("login needs a terminal")
		}
		fmt.Fprintf(e.stdout, "Account [%s]: ", defaultAdminAccount)
		var err error
		if name, err = e.line(); err != nil {
			return "", fmt.Errorf("read the account name: %w", err)
		}
		if name == "" {
			name = defaultAdminAccount
		}
		if pw, err = e.secretPrompt("Password: "); err != nil {
			return "", err
		}
	}
	if pw == "" {
		return "", usageErrorf("the password is empty")
	}
	client := &api.AdminClient{BaseURL: adminURL}
	// One context per HTTP call: the person types between the calls.
	login := func(pw string) (api.AdminLoginResponse, error) {
		cctx, cancel := context.WithTimeout(ctx, loginTimeout)
		defer cancel()
		return client.Login(cctx, api.AdminLoginRequest{Name: name, Password: pw})
	}
	resp, err := login(pw)
	if err != nil {
		return "", adminConnectError(err, adminURL, "the account name or password")
	}
	if !resp.MustChangePassword {
		return resp.Token, nil
	}
	if o.passwordStdin {
		return "", &exitErr{exitUsage, "the account " + name + " must change its password first; run \"obs-cli admin login\" in a terminal (nothing was saved)"}
	}
	fmt.Fprintf(e.stdout, "The password of %s must be changed now (at least %d characters).\n", name, minNewPassword)
	next, err := e.newPasswordPrompt()
	if err != nil {
		return "", err
	}
	client.Token = resp.Token
	pctx, pcancel := context.WithTimeout(ctx, loginTimeout)
	_, err = client.Passwd(pctx, api.AdminPasswdRequest{Old: pw, New: next})
	pcancel()
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code == api.CodeBadRequest {
			return "", &exitErr{exitUsage, ae.Message + " (the password was not changed; nothing was saved)"}
		}
		return "", adminConnectError(err, adminURL, "the session")
	}
	fmt.Fprintln(e.stdout, "Password changed.")
	client.Token = ""
	resp, err = login(next)
	if err != nil {
		return "", fmt.Errorf("the password was changed, but logging in again failed: %w", err)
	}
	return resp.Token, nil
}

// minNewPassword mirrors the server's rule for the prompt text only; the
// server decides.
const minNewPassword = 12

// secretPrompt reads one secret line without echo.
func (e *env) secretPrompt(prompt string) (string, error) {
	if e.readSecret == nil {
		return "", usageErrorf("this needs a terminal")
	}
	fmt.Fprint(e.stdout, prompt)
	s, err := e.readSecret()
	fmt.Fprintln(e.stdout)
	if err != nil {
		return "", fmt.Errorf("read the password: %w", err)
	}
	return s, nil
}

// newPasswordPrompt asks twice for a new password.
func (e *env) newPasswordPrompt() (string, error) {
	a, err := e.secretPrompt("New password: ")
	if err != nil {
		return "", err
	}
	b, err := e.secretPrompt("New password again: ")
	if err != nil {
		return "", err
	}
	if a != b {
		return "", &exitErr{exitUsage, "the two passwords differ; nothing changed"}
	}
	return a, nil
}

func setupAdminPasswd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		if !c.env.tty() {
			return usageErrorf("passwd needs a terminal")
		}
		if !strings.HasPrefix(c.client.Token, adminSessionPrefix) {
			return &exitErr{exitUsage, `an admin key has no password; log in with an account first: "obs-cli admin login"`}
		}
		old, err := c.env.secretPrompt("Old password: ")
		if err != nil {
			return err
		}
		next, err := c.env.newPasswordPrompt()
		if err != nil {
			return err
		}
		resp, err := c.client.Passwd(ctx, api.AdminPasswdRequest{Old: old, New: next})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "password of %s changed; its other sessions ended\n", resp.Name)
		return nil
	}
}

// adminSessionPrefix starts every session token the server issues.
const adminSessionPrefix = "obsadm_"

// adminLogout forgets the saved admin key and address. The key file is only
// removed (a file written by an earlier version) when it is a .key file inside the obs-cli config directory.
func (e *env) adminLogout() error {
	doc, err := e.loadConfigDoc()
	if err != nil {
		return err
	}
	entry, ok := doc["admin"].(map[string]any)
	if _, exists := doc["admin"]; !exists {
		return &exitErr{exitNotFound, "no admin key saved in " + e.configPath()}
	}
	var keyFile string
	if ok {
		keyFile = entryKeyFile(e, entry)
		e.endServerSession(e.adminEntryKey(entry), entry)
	}
	delete(doc, "admin")
	cfgBytes, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := writeFilesAtomic(e.configDir(), fileWrite{e.configPath(), cfgBytes}); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	fmt.Fprintf(e.stdout, "Removed the admin entry from %s\n", e.configPath())
	if keyFile != "" && e.ownsKeyFile(keyFile) {
		if err := os.Remove(keyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove key file: %w", err)
		}
		fmt.Fprintf(e.stdout, "Removed %s\n", keyFile)
	}
	return nil
}

// endServerSession ends the saved session on the server, best effort: the
// local entry is removed either way, and an admin key (no session) is left
// alone.
// adminEntryKey reads the key of a raw admin entry: the inline api_key, else
// the content of its key file; "" when neither is usable.
func (e *env) adminEntryKey(entry map[string]any) string {
	if s, _ := entry["api_key"].(string); strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if f := entryKeyFile(e, entry); f != "" {
		if data, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	return ""
}

func (e *env) endServerSession(tok string, entry map[string]any) {
	if !strings.HasPrefix(tok, adminSessionPrefix) {
		return
	}
	u, _ := entry["url"].(string)
	if u == "" {
		u = defaultAdminURL
	}
	if checkAdminURL(u) != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()
	if err := (&api.AdminClient{BaseURL: u, Token: tok}).Logout(cctx); err != nil {
		fmt.Fprintf(e.stderr, "warning: could not end the session on %s (%v); it expires on its own within 12 hours\n", u, err)
		return
	}
	fmt.Fprintln(e.stdout, "Ended the session on the server.")
}

func setupAdminWhoami(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Whoami(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		if resp.Account != "" {
			fmt.Fprintf(c.out, "account: %s\nsession expires: %s\n", resp.Account, fmtSessionTime(resp.Expires))
			if resp.MustChangePassword {
				fmt.Fprintln(c.out, "must change password: yes (run obs-cli admin passwd)")
			}
			return nil
		}
		fmt.Fprintf(c.out, "admin key: %s\nexpires:   %s\n", resp.Key, fmtTime(resp.Expires))
		return nil
	}
}

// setupAdminBackup is `admin backup` (a git bundle) and `admin archive` (a
// tar.gz). The file is written next to its final name and renamed when the
// download is complete, so an interrupted run leaves no half file.
func setupAdminBackup(archive bool) func(*flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
		vault := fs.String("vault", "", "vault to back up")
		out := fs.String("o", "", "output file (default obs-srv-<vault>-YYYY-MM-DD.bundle or .tar.gz in the current directory; - for stdout)")
		fs.StringVar(out, "output", "", "same as -o")
		return func(ctx context.Context, c *adminCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
				return err
			}
			if *vault == "" {
				return usageErrorf("--vault is required")
			}
			if err := checkVault(*vault, "--vault"); err != nil {
				return err
			}
			ext, what := ".bundle", "git bundle"
			if archive {
				ext, what = ".tar.gz", "tar.gz"
			}
			dst := *out
			if dst == "" {
				dst = fmt.Sprintf("obs-srv-%s-%s%s", *vault, time.Now().Format(time.DateOnly), ext)
			}
			fetch := c.client.Backup
			if archive {
				fetch = c.client.Archive
			}
			var n int64
			if dst == "-" {
				var err error
				if n, err = fetch(ctx, *vault, c.out); err != nil {
					return err
				}
			} else {
				tmp, err := os.CreateTemp(filepath.Dir(dst), ".obs-cli-download-*")
				if err != nil {
					return fmt.Errorf("create %s: %w", dst, err)
				}
				defer os.Remove(tmp.Name())
				n, err = fetch(ctx, *vault, tmp)
				if cerr := tmp.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					return err
				}
				if err := os.Chmod(tmp.Name(), 0o600); err != nil {
					return err
				}
				if err := os.Rename(tmp.Name(), dst); err != nil {
					return fmt.Errorf("write %s: %w", dst, err)
				}
			}
			hint := fmt.Sprintf("restore: git clone %s <dir> && obs-cli admin import --vault %s --force <dir>", dst, *vault)
			if archive {
				hint = fmt.Sprintf("restore: mkdir <dir> && tar -C <dir> -xzf %s && obs-cli admin import --vault %s --force <dir>", dst, *vault)
			}
			log := c.out
			if dst == "-" {
				log = c.env.stderr
			}
			fmt.Fprintf(log, "wrote %s (%s of vault %s, %d bytes)\n%s\n", dst, what, *vault, n, hint)
			return nil
		}
	}
}

func humanBytes(n int64) string {
	const k = 1024
	switch {
	case n < k:
		return fmt.Sprintf("%d B", n)
	case n < k*k:
		return fmt.Sprintf("%.1f KiB", float64(n)/k)
	case n < k*k*k:
		return fmt.Sprintf("%.1f MiB", float64(n)/(k*k))
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/(k*k*k))
}

// setupAdminImport is `admin import`: it tars the directory on the fly
// (gzip, hidden entries and .git included) and uploads it. The walk before the
// upload fails early on anything the server would refuse (links, special
// files), so nothing is sent for a directory that cannot be imported.
func setupAdminImport(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	vault := fs.String("vault", "", "vault to import into (it must exist)")
	force := fs.Bool("force", false, "replace a vault that has content; the old content is kept next to it on the server")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a directory"); err != nil {
			return err
		}
		if *vault == "" {
			return usageErrorf("--vault is required")
		}
		if err := checkVault(*vault, "--vault"); err != nil {
			return err
		}
		dir := args[0]
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return usageErrorf("%s is not a directory", dir)
		}
		files, size, err := scanImportDir(dir)
		if err != nil {
			return err
		}
		fmt.Fprintf(c.env.stderr, "uploading %d files (%s) from %s to vault %s\n", files, humanBytes(size), dir, *vault)
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(writeTarGz(ctx, dir, pw)) }()
		resp, err := c.client.Import(ctx, *vault, *force, pr)
		pr.CloseWithError(errors.New("upload finished"))
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "imported %d files (%s) into vault %s\n", resp.Files, humanBytes(resp.Bytes), resp.Vault)
		if resp.Replaced != "" {
			fmt.Fprintf(c.out, "the previous content of the vault was kept on the server in %s; delete it when you no longer need it\n", resp.Replaced)
		}
		return nil
	}
}

// scanImportDir counts what will be uploaded and refuses what the server
// would: anything that is not a regular file or a directory.
func scanImportDir(dir string) (files int, size int64, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if rel, rerr := filepath.Rel(dir, p); rerr == nil && rel != "." {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) > 64 {
				return usageErrorf("%s is more than 64 directories deep", rel)
			}
			for i, part := range parts {
				// Only the top-level .git can be imported: a repository nested in
				// the profile would let its config name programs for git to run.
				if api.IsDotGitName(part) && !(i == 0 && part == ".git") {
					return usageErrorf("%s has a %q component: only the top-level .git of a profile can be imported, not a nested repository (move it out or remove its .git)", rel, part)
				}
			}
		}
		switch {
		case d.IsDir():
		case d.Type().IsRegular():
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			files++
			size += info.Size()
		default:
			rel, _ := filepath.Rel(dir, p)
			return usageErrorf("%s is a symbolic link or a special file; only regular files and directories can be imported", rel)
		}
		return nil
	})
	return files, size, err
}

// writeTarGz writes dir as a gzip-compressed tar with root-relative names.
func writeTarGz(ctx context.Context, dir string, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("%s changed while uploading: not a regular file or directory", rel)
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.CopyN(tw, f, hdr.Size)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// profileUsingFile names a profile entry whose key file is the same file as
// path (compared with os.SameFile, so links and case-insensitive names count),
// or "" if there is none.
func (e *env) profileUsingFile(path string) string {
	target, err := os.Stat(path)
	if err != nil {
		return "" // no such file yet: nothing can be the same file
	}
	cfg, err := e.loadConfig()
	if err != nil {
		return ""
	}
	for name, v := range cfg.Profiles {
		for _, f := range []string{v.APIKeyFile, v.TokenFile} {
			if f == "" {
				continue
			}
			if st, err := os.Stat(e.expandHome(f)); err == nil && os.SameFile(st, target) {
				return name
			}
		}
	}
	return ""
}
