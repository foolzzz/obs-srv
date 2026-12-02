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

// adminKeyFileName starts with a dot: a profile (vault) entry is named from a
// letter or digit, so no entry can ever own this file.
const adminKeyFileName = ".admin.key"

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
		if key == "" && cfg.Admin.APIKeyFile != "" {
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
		return "", "", &exitErr{exitUsage, `no admin key configured; run "obs-cli admin login" (or set OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE). Create the first admin key with "obs-srv admin-key gen --name NAME" on the server`}
	}
	fmt.Fprintln(e.stdout, "No admin key configured.")
	fmt.Fprint(e.stdout, "Run `obs-cli admin login` now? [Y/n] ")
	ans, err := e.line()
	if err != nil {
		return "", "", &exitErr{exitUsage, "no admin key configured"}
	}
	if a := strings.ToLower(ans); a != "" && a != "y" && a != "yes" {
		return "", "", &exitErr{exitUsage, ""}
	}
	if err := e.adminLogin(ctx, "", false); err != nil {
		return "", "", err
	}
	return e.resolveAdmin(ctx)
}

func setupAdminLogin(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	urlFlag := fs.String("url", "", "admin interface URL (default "+defaultAdminURL+")")
	keyStdin := fs.Bool("api-key-stdin", false, "read the admin key from stdin")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		return c.env.adminLogin(ctx, *urlFlag, *keyStdin)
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

// adminLogin asks for (or takes) the address and admin key, checks them with
// the admin whoami call, and only then writes the key file and the config
// entry, together or not at all.
func (e *env) adminLogin(ctx context.Context, rawURL string, keyStdin bool) error {
	prompts := !keyStdin
	if prompts && !e.tty() {
		return usageErrorf("login needs a terminal; in scripts use --url URL --api-key-stdin")
	}
	doc, err := e.loadConfigDoc()
	if err != nil {
		return err
	}
	if _, exists := doc["admin"]; exists && prompts {
		fmt.Fprint(e.stdout, "An admin key is already configured. Overwrite? [y/N] ")
		ans, _ := e.line()
		if a := strings.ToLower(ans); a != "y" && a != "yes" {
			return &exitErr{exitError, "aborted, nothing changed"}
		}
	}
	if rawURL == "" && keyStdin {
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
	if err := checkAdminURL(adminURL); err != nil { // before the key goes anywhere
		return err
	}

	var key string
	if keyStdin {
		b, err := io.ReadAll(io.LimitReader(e.stdin, maxKeyBytes+1))
		if err != nil {
			return fmt.Errorf("read the admin key from stdin: %w", err)
		}
		key = strings.TrimSpace(string(b))
	} else {
		if e.readSecret == nil {
			return usageErrorf("login needs a terminal")
		}
		fmt.Fprint(e.stdout, "Admin key (obs_...): ")
		key, err = e.readSecret()
		fmt.Fprintln(e.stdout)
		if err != nil {
			return fmt.Errorf("read the admin key: %w", err)
		}
		key = strings.TrimSpace(key)
	}
	if key == "" || len(key) > maxKeyBytes || strings.ContainsAny(key, " \t\r\n") {
		return usageErrorf("the admin key is empty, too long or contains whitespace")
	}

	vctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	who, err := (&api.AdminClient{BaseURL: adminURL, Token: key}).Whoami(vctx)
	if err != nil {
		var ae *api.Error
		switch {
		case errors.As(err, &ae) && ae.Code == api.CodeUnauthorized:
			return &exitErr{exitUsage, "the admin key was rejected by " + adminURL + "; nothing was saved"}
		case errors.As(err, &ae):
			return fmt.Errorf("%s answered: %w (nothing was saved)", adminURL, err)
		}
		return fmt.Errorf("cannot reach %s: %w (nothing was saved; is the admin port published or port-forwarded?)", adminURL, err)
	}
	exp := "never"
	if who.Expires != nil {
		exp = who.Expires.UTC().Format(time.DateOnly)
	}
	fmt.Fprintf(e.stdout, "Connected: admin key=%s, expires %s\n", who.Key, exp)

	keyPath := filepath.Join(e.configDir(), adminKeyFileName)
	if clash := e.profileUsingFile(keyPath); clash != "" {
		return usageErrorf("the vault %q already uses %s as its key file; logging in would overwrite that key (nothing was saved)", clash, keyPath)
	}
	doc["admin"] = map[string]any{"url": adminURL, "api_key_file": keyPath}
	cfgBytes, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := writeFilesAtomic(e.configDir(),
		fileWrite{keyPath, []byte(key + "\n")},
		fileWrite{e.configPath(), cfgBytes}); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	fmt.Fprintf(e.stdout, "Saved to %s\n", e.configPath())
	return nil
}

// adminLogout forgets the saved admin key and address. The key file is only
// removed when it is the .admin.key inside the obs-cli config directory.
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
		if s, _ := entry["api_key_file"].(string); s != "" {
			keyFile = e.expandHome(s)
		}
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
		fmt.Fprintf(c.out, "admin key: %s\nexpires:   %s\n", resp.Key, fmtTime(resp.Expires))
		return nil
	}
}

// setupAdminBackup is `admin backup` (a git bundle) and `admin archive` (a
// tar.gz). The file is written next to its final name and renamed when the
// download is complete, so an interrupted run leaves no half file.
func setupAdminBackup(archive bool) func(*flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
		space := fs.String("space", "", "space to back up")
		out := fs.String("o", "", "output file (default obs-srv-<space>-YYYY-MM-DD.bundle or .tar.gz in the current directory; - for stdout)")
		fs.StringVar(out, "output", "", "same as -o")
		return func(ctx context.Context, c *adminCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
				return err
			}
			if *space == "" {
				return usageErrorf("--space is required")
			}
			if err := checkSpace(*space, "--space"); err != nil {
				return err
			}
			ext, what := ".bundle", "git bundle"
			if archive {
				ext, what = ".tar.gz", "tar.gz"
			}
			dst := *out
			if dst == "" {
				dst = fmt.Sprintf("obs-srv-%s-%s%s", *space, time.Now().Format(time.DateOnly), ext)
			}
			fetch := c.client.Backup
			if archive {
				fetch = c.client.Archive
			}
			var n int64
			if dst == "-" {
				var err error
				if n, err = fetch(ctx, *space, c.out); err != nil {
					return err
				}
			} else {
				tmp, err := os.CreateTemp(filepath.Dir(dst), ".obs-cli-download-*")
				if err != nil {
					return fmt.Errorf("create %s: %w", dst, err)
				}
				defer os.Remove(tmp.Name())
				n, err = fetch(ctx, *space, tmp)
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
			hint := fmt.Sprintf("restore: git clone %s <dir> && obs-cli admin import --space %s --force <dir>", dst, *space)
			if archive {
				hint = fmt.Sprintf("restore: mkdir <dir> && tar -C <dir> -xzf %s && obs-cli admin import --space %s --force <dir>", dst, *space)
			}
			log := c.out
			if dst == "-" {
				log = c.env.stderr
			}
			fmt.Fprintf(log, "wrote %s (%s of space %s, %d bytes)\n%s\n", dst, what, *space, n, hint)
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
	space := fs.String("space", "", "space to import into (it must exist)")
	force := fs.Bool("force", false, "replace a space that has content; the old content is kept next to it on the server")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a directory"); err != nil {
			return err
		}
		if *space == "" {
			return usageErrorf("--space is required")
		}
		if err := checkSpace(*space, "--space"); err != nil {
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
		fmt.Fprintf(c.env.stderr, "uploading %d files (%s) from %s to space %s\n", files, humanBytes(size), dir, *space)
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(writeTarGz(ctx, dir, pw)) }()
		resp, err := c.client.Import(ctx, *space, *force, pr)
		pr.CloseWithError(errors.New("upload finished"))
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "imported %d files (%s) into space %s\n", resp.Files, humanBytes(resp.Bytes), resp.Space)
		if resp.Replaced != "" {
			fmt.Fprintf(c.out, "the previous content of the space was kept on the server in %s; delete it when you no longer need it\n", resp.Replaced)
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
				// the vault would let its config name programs for git to run.
				if api.IsDotGitName(part) && !(i == 0 && part == ".git") {
					return usageErrorf("%s has a %q component: only the top-level .git of a vault can be imported, not a nested repository (move it out or remove its .git)", rel, part)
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

// profileUsingFile names a vault entry whose key file is the same file as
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
	for name, v := range cfg.Vaults {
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
