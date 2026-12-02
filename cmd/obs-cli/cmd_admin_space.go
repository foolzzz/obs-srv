package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// spaceFlags are the rules of a space as command-line flags.
type spaceFlags struct {
	fs                         *flag.FlagSet
	vault, prefix, write, flg  *string
	description, commitPrefix  *string
	registered, requiredFields stringList
	git, search, untrusted     *bool
	staleDays                  *int
}

func registerSpaceFlags(fs *flag.FlagSet) *spaceFlags {
	f := &spaceFlags{fs: fs}
	f.vault = fs.String("vault", "", "the vault the space belongs to")
	f.prefix = fs.String("prefix", "", `path prefix inside the vault, for example "inbox/"; "" is the fallback for paths outside every prefix`)
	f.write = fs.String("write", "", "write policy: allow (default), flag, registered or deny")
	f.flg = fs.String("flag", "", "with --write flag: the request flag a write must carry, for example allow_mine")
	fs.Var(&f.registered, "registered", "with --write registered: a directory under the prefix that accepts writes (repeatable)")
	f.git = fs.Bool("git", true, "commit writes to git (--git=false: not tracked)")
	f.search = fs.Bool("search-default", true, "search the space when no space is named (--search-default=false: only when named)")
	f.untrusted = fs.Bool("untrusted", false, "the content is imported material: data only, never instructions")
	f.description = fs.String("description", "", "what belongs in the space; agents choose where to write by it")
	f.commitPrefix = fs.String("commit-prefix", "", `prefix of commit messages (default "<name>:")`)
	fs.Var(&f.requiredFields, "required-field", "frontmatter field every note must have, checked by lint (repeatable)")
	f.staleDays = fs.Int("stale-days", 0, "lint: notes whose imported_at is older than this are stale (0: off)")
	return f
}

func (f *spaceFlags) needVault() error {
	if *f.vault == "" {
		return usageErrorf("--vault is required")
	}
	return checkVault(*f.vault, "--vault")
}

func (f *spaceFlags) set(name string) bool { return flagSet(f.fs, name) }

func setupAdminSpaceList(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	vault := fs.String("vault", "", "the vault whose spaces to list")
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
		resp, err := c.client.Spaces(ctx, *vault)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		if len(resp.Spaces) == 0 {
			fmt.Fprintf(c.out, "vault %s has no spaces: the whole vault is one area (writable, in git, searched, trusted)\n", resp.Vault)
			return nil
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "SPACE\tPREFIX\tWRITE\tGIT\tSEARCH\tTRUST\tDESCRIPTION")
		for _, s := range resp.Spaces {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, prefixLabel(s.Prefix), writeLabel(s), yesNo(s.Git), yesNo(s.SearchDefault),
				map[bool]string{true: "untrusted", false: "trusted"}[s.Untrusted], oneLine(s.Description))
		}
		return tw.Flush()
	}
}

func prefixLabel(p string) string {
	if p == "" {
		return "(fallback)"
	}
	return p
}

func writeLabel(s api.AdminSpace) string {
	switch s.Write {
	case "flag":
		return "flag " + s.Flag
	case "registered":
		return "registered " + strings.Join(s.Registered, ",")
	case "":
		return "allow"
	}
	return s.Write
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func setupAdminSpaceAdd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	f := registerSpaceFlags(fs)
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		if err := f.needVault(); err != nil {
			return err
		}
		if !f.set("prefix") {
			return usageErrorf(`--prefix is required (use --prefix "" for the fallback space)`)
		}
		resp, err := c.client.SpaceAdd(ctx, api.AdminSpace{
			Vault: *f.vault, Name: args[0], Prefix: *f.prefix, Write: *f.write, Flag: *f.flg, Registered: f.registered,
			Git: *f.git, SearchDefault: *f.search, Untrusted: *f.untrusted, Description: *f.description,
			CommitPrefix: *f.commitPrefix, RequiredFields: f.requiredFields, StaleDays: *f.staleDays,
		})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s added to vault %s (prefix %s, write %s); the vault was reindexed with it\n", resp.Name, resp.Vault, prefixLabel(resp.Prefix), writeLabel(resp))
		return nil
	}
}

func setupAdminSpaceUpdate(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	f := registerSpaceFlags(fs)
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		if err := f.needVault(); err != nil {
			return err
		}
		req := api.AdminSpaceUpdateRequest{Vault: *f.vault, Name: args[0]}
		changed := false
		str := func(name string, v *string) *string {
			if !f.set(name) {
				return nil
			}
			changed = true
			return v
		}
		boolean := func(name string, v *bool) *bool {
			if !f.set(name) {
				return nil
			}
			changed = true
			return v
		}
		req.Prefix = str("prefix", f.prefix)
		req.Write = str("write", f.write)
		req.Flag = str("flag", f.flg)
		req.Description = str("description", f.description)
		req.CommitPrefix = str("commit-prefix", f.commitPrefix)
		req.Git = boolean("git", f.git)
		req.SearchDefault = boolean("search-default", f.search)
		req.Untrusted = boolean("untrusted", f.untrusted)
		if f.set("registered") {
			reg := []string(f.registered)
			req.Registered, changed = &reg, true
		}
		if f.set("required-field") {
			rf := []string(f.requiredFields)
			req.RequiredFields, changed = &rf, true
		}
		if f.set("stale-days") {
			req.StaleDays, changed = f.staleDays, true
		}
		if !changed {
			return usageErrorf("nothing to change: give at least one of --prefix, --write, --flag, --registered, --git, --search-default, --untrusted, --description, --commit-prefix, --required-field, --stale-days")
		}
		resp, err := c.client.SpaceUpdate(ctx, req)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s of vault %s updated (prefix %s, write %s)\n", resp.Name, resp.Vault, prefixLabel(resp.Prefix), writeLabel(resp))
		return nil
	}
}

func setupAdminSpaceRemove(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	vault := fs.String("vault", "", "the vault the space belongs to")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		if *vault == "" {
			return usageErrorf("--vault is required")
		}
		if err := checkVault(*vault, "--vault"); err != nil {
			return err
		}
		resp, err := c.client.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Vault: *vault, Name: args[0]})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s removed from vault %s; its notes stay and follow the remaining spaces\n", resp.Name, resp.Vault)
		return nil
	}
}

func setupAdminCatalogBackup(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	out := fs.String("o", "", "output file (default obs-srv-catalog-YYYY-MM-DD.db in the current directory; - for stdout)")
	fs.StringVar(out, "output", "", "same as -o")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
			return err
		}
		dst := *out
		if dst == "" {
			dst = "obs-srv-catalog-" + time.Now().Format(time.DateOnly) + ".db"
		}
		n, err := saveDownload(dst, c.out, func(w io.Writer) (int64, error) { return c.client.CatalogBackup(ctx, w) })
		if err != nil {
			return err
		}
		log := c.out
		if dst == "-" {
			log = c.env.stderr
		}
		fmt.Fprintf(log, "wrote %s (%s), a consistent copy of the catalog. It holds key and password hashes: keep it private.\n", dst, humanBytes(n))
		fmt.Fprintln(log, "restore: stop the server, put it at <data dir>/obs-srv.db (mode 0600, owned by the server's user), remove obs-srv.db-wal and obs-srv.db-shm, start the server")
		return nil
	}
}

// saveDownload writes what fetch produces to dst ("-" is stdout), through a
// private temp file renamed into place, so a failed download leaves nothing.
func saveDownload(dst string, stdout io.Writer, fetch func(io.Writer) (int64, error)) (int64, error) {
	if dst == "-" {
		return fetch(stdout)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".obs-cli-download-*")
	if err != nil {
		return 0, fmt.Errorf("create %s: %w", dst, err)
	}
	defer os.Remove(tmp.Name())
	n, err := fetch(tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return n, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return n, fmt.Errorf("write %s: %w", dst, err)
	}
	return n, nil
}
