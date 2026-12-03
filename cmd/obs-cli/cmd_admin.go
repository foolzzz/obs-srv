package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// The admin interface: vaults, users and API keys. It talks to the server's
// loopback admin listener with an admin key, not with the key the other
// commands use. Address and key come from OBS_ADMIN_URL and OBS_ADMIN_KEY or
// OBS_ADMIN_KEY_FILE, else from the `admin:` entry that `obs-cli admin login`
// writes to the config file; the address defaults to http://127.0.0.1:6066.
const defaultAdminURL = "http://127.0.0.1:6066"

type adminCtx struct {
	env    *env
	client *api.AdminClient
	json   bool
	out    io.Writer
}

type adminCommand struct {
	name  string // "vault add"
	usage string
	help  string
	setup func(fs *flag.FlagSet) func(ctx context.Context, c *adminCtx, args []string) error
	// local commands (login, logout) work on the config file and need no
	// admin key; their adminCtx has no client.
	local bool
}

var adminCommands = []adminCommand{
	{name: "login", usage: "admin login [--url URL] [--password-stdin [--name NAME]] [--api-key-stdin]", help: "Log in with an account name (default admin) and password, both typed (the password without echo). A new server has the account admin with a random initial password in the file initial-admin-password in its data directory; the first login asks for a new password. The session token (12 hours) is saved in the obs-cli config file (mode 0600) as api_key in the admin section, with the address, only after the server accepted it. --password-stdin takes the password from stdin for scripts; --api-key-stdin saves an admin key from stdin instead.", setup: setupAdminLogin, local: true},
	{name: "logout", usage: "admin logout", help: "Forget the saved admin login (session token or key) and address.", setup: setupAdminLogout, local: true},
	{name: "passwd", usage: "admin passwd", help: "Change the password of the account you are logged in as (old password, then the new one twice; at least 12 characters). Ends the account's other sessions.", setup: setupAdminPasswd},
	{name: "whoami", usage: "admin whoami", help: "Show how you are authenticated: the account and when its session expires, or the admin key and its expiry.", setup: setupAdminWhoami},
	{name: "import", usage: "admin import --vault V [--force] DIR", help: "Upload a vault directory (hidden entries and .git included) into a vault that exists. The vault must be empty unless --force, which keeps its old content in a directory next to it on the server and says where.", setup: setupAdminImport},
	{name: "backup", usage: "admin backup --vault V [-o FILE]", help: "Download a git bundle of every ref of a vault (consistent: taken under the vault's write lock). Default file obs-srv-<vault>-YYYY-MM-DD.bundle.", setup: setupAdminBackup(false)},
	{name: "archive", usage: "admin archive --vault V [-o FILE]", help: "Download a tar.gz of the vault directory, including the files git does not track (consistent: taken under the vault's write lock). Default file obs-srv-<vault>-YYYY-MM-DD.tar.gz.", setup: setupAdminBackup(true)},
	{name: "vault add", usage: "admin vault add <name> [--description D]", help: "Create a vault (a directory, a git repository and an index of its own) and serve it at once. It has no spaces: the whole vault is one area until you add some.", setup: setupAdminVaultAdd},
	{name: "vault update", usage: "admin vault update <name> --description D", help: "Change a vault's description.", setup: setupAdminVaultUpdate},
	{name: "vault remove", usage: "admin vault remove <name> [--force]", help: "Remove a vault and its spaces from the catalog and stop serving it. Its data stays on disk; the audit log keeps the removed definition. Refused while keys are bound to it, unless --force, which unbinds them.", setup: setupAdminVaultRemove},
	{name: "vault list", usage: "admin vault list", help: "List the vaults.", setup: setupAdminVaultList},
	{name: "space list", usage: "admin space list --vault V", help: "List the spaces of a vault: path prefixes with their own rules. A vault without spaces is one area: writable, in git, searched, trusted.", setup: setupAdminSpaceList},
	{name: "space add", usage: "admin space add --vault V <name> --prefix P [--write allow|flag|registered|deny] [--flag F] [--registered DIR]... [--git=false] [--search-default=false] [--untrusted] [--description D]", help: "Add a space to a vault: the notes under the prefix follow its rules (write policy, git, default search, trust). The vault is reindexed at once; other vaults are not touched.", setup: setupAdminSpaceAdd},
	{name: "space update", usage: "admin space update --vault V <name> [--prefix P] [--write W] [--flag F] [--registered DIR]... [--git=BOOL] [--search-default=BOOL] [--untrusted=BOOL] [--description D]", help: "Change the rules of a space; only the flags given change. The vault is reindexed at once.", setup: setupAdminSpaceUpdate},
	{name: "space remove", usage: "admin space remove --vault V <name>", help: "Remove a space. Its notes stay and follow the vault's remaining spaces (or the fallback).", setup: setupAdminSpaceRemove},
	{name: "catalog-backup", usage: "admin catalog-backup [-o FILE]", help: "Download a consistent copy of the catalog (vaults, spaces, users, keys, admin credentials, audit) as a SQLite file. It holds key and password hashes: keep it private.", setup: setupAdminCatalogBackup},
	{name: "user add", usage: "admin user add <name>", help: "Create a user (the git author of what its keys write).", setup: setupAdminUserAdd},
	{name: "user disable", usage: "admin user disable <name>", help: "Disable a user: its keys stop working at once.", setup: setupAdminUserSet(true)},
	{name: "user enable", usage: "admin user enable <name>", help: "Enable a disabled user.", setup: setupAdminUserSet(false)},
	{name: "user list", usage: "admin user list", help: "List the users.", setup: setupAdminUserList},
	{name: "key add", usage: "admin key add --user U --name N --vault V [--vault V]... [--expires YYYY-MM-DD] [--write SPACE]... [--read-only]", help: "Create an API key for a user. The key is printed once. --write (repeatable) limits the spaces the key may write in every --vault; --read-only makes it read-only there.", setup: setupAdminKeyAdd},
	{name: "key bind", usage: "admin key bind --user U --name N --vault V", help: "Bind a key to one more vault.", setup: setupAdminKeyBind(true)},
	{name: "key unbind", usage: "admin key unbind --user U --name N --vault V", help: "Remove a vault from a key (it keeps at least one).", setup: setupAdminKeyBind(false)},
	{name: "key scope", usage: "admin key scope --user U --name N --vault V (--write SPACE [--write SPACE]... | --read-only | --any)", help: "Limit the spaces a key may write in a vault (--write, repeatable), make it read-only there, or lift the limit (--any). Space rules still apply on top.", setup: setupAdminKeyScope},
	{name: "key revoke", usage: "admin key revoke --user U --name N", help: "Delete a key: it stops working at once.", setup: setupAdminKeyRevoke},
	{name: "key list", usage: "admin key list", help: "List the keys (never the keys themselves or their hashes).", setup: setupAdminKeyList},
	{name: "audit", usage: "admin audit [--limit N] [--before ID]", help: "List the audit log, newest first: every change of the catalog (through this interface, a local obs-srv command or the seed import), logins, backups, archives and imports.", setup: setupAdminAudit},
}

func adminUsageLines() string {
	var b strings.Builder
	for _, c := range adminCommands {
		fmt.Fprintf(&b, "  %s\n", c.usage)
	}
	return b.String()
}

func adminTopUsage() string {
	return "usage: obs-cli admin <command> [args] [--json]\n\ncommands:\n" + adminUsageLines() +
		"\nConnection: OBS_ADMIN_URL and OBS_ADMIN_KEY (or OBS_ADMIN_KEY_FILE), else the entry `obs-cli admin login` saved; the address defaults to " + defaultAdminURL + ".\n" +
		"The admin interface is published on the host's loopback address (Docker) or reached with kubectl port-forward pod/obs-srv-0 6066 (Kubernetes).\n"
}

func findAdminCommand(args []string) (*adminCommand, []string) {
	if len(args) >= 2 {
		for i := range adminCommands {
			if adminCommands[i].name == args[0]+" "+args[1] {
				return &adminCommands[i], args[2:]
			}
		}
	}
	if len(args) >= 1 {
		for i := range adminCommands {
			if adminCommands[i].name == args[0] {
				return &adminCommands[i], args[1:]
			}
		}
	}
	return nil, nil
}

// runAdmin runs "obs-cli admin ...". args is everything after "admin".
func runAdmin(ctx context.Context, e *env, g *globalFlags, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(e.stderr, adminTopUsage())
		return exitUsage
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(e.stdout, adminTopUsage())
		return exitOK
	}
	cmd, rest := findAdminCommand(args)
	if cmd == nil {
		return e.fail(usageErrorf("unknown admin command %q (run obs-cli admin help)", strings.Join(args[:min(len(args), 2)], " ")))
	}
	fs := flag.NewFlagSet("admin "+cmd.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", g.json, "print the raw JSON response")
	do := cmd.setup(fs)
	pos, err := parseInterspersed(fs, rest, false)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(e.stdout, "usage: obs-cli %s\n\n%s\n", cmd.usage, cmd.help)
		return exitOK
	}
	if err != nil {
		return e.fail(usageErrorf("admin %s: %v\nusage: obs-cli %s", cmd.name, err, cmd.usage))
	}
	c := &adminCtx{env: e, json: *asJSON, out: e.stdout}
	var adminURL string
	if !cmd.local {
		var key string
		var err error
		adminURL, key, err = e.resolveAdmin(ctx)
		if errors.Is(err, errAdminNotConfigured) {
			adminURL, key, err = e.adminFirstRun(ctx)
		}
		if err != nil {
			return e.fail(err)
		}
		if err := checkAdminURL(adminURL); err != nil {
			return e.fail(err)
		}
		c.client = &api.AdminClient{BaseURL: adminURL, Token: key}
	}
	err = do(ctx, c, pos)
	if err != nil && !cmd.local && sessionRejected(err, c.client.Token) && !e.credentialFromEnv() {
		// The session ran out or was ended (12 hours, a restart, a password
		// change). The call was refused before it did anything, so after a new
		// login it can simply run again.
		if err = e.sessionExpired(ctx, adminURL); err == nil {
			var key string
			if adminURL, key, err = e.resolveAdmin(ctx); err == nil {
				c.client = &api.AdminClient{BaseURL: adminURL, Token: key}
				err = do(ctx, c, pos)
			}
		}
	}
	if err != nil && !cmd.local && sessionRejected(err, c.client.Token) && e.credentialFromEnv() {
		return e.fail(&exitErr{exitUsage, `the admin session in OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE has expired or was ended; run "obs-cli admin login", then unset the variable or put the new token there`})
	}
	if err != nil {
		var ue *usageError
		if errors.As(err, &ue) {
			return e.fail(usageErrorf("admin %s: %s\nusage: obs-cli %s", cmd.name, ue.msg, cmd.usage))
		}
		return e.fail(err)
	}
	return exitOK
}

// credentialFromEnv reports whether the admin credential in use comes from
// OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE, which a new login (saved to the config
// file) would not replace.
func (e *env) credentialFromEnv() bool {
	return strings.TrimSpace(e.getenv("OBS_ADMIN_KEY")) != "" || e.getenv("OBS_ADMIN_KEY_FILE") != ""
}

// sessionRejected reports whether err is the server refusing a session token.
func sessionRejected(err error, token string) bool {
	var ae *api.Error
	return strings.HasPrefix(token, adminSessionPrefix) && errors.As(err, &ae) && ae.Code == api.CodeUnauthorized
}

// sessionExpired offers a new login on a terminal; elsewhere it fails with a
// hint (exit 2).
func (e *env) sessionExpired(ctx context.Context, adminURL string) error {
	if !e.tty() {
		return &exitErr{exitUsage, `the admin session has expired or was ended; run "obs-cli admin login" again (scripts: --password-stdin, or use an admin key)`}
	}
	fmt.Fprint(e.stdout, "The admin session has expired. Log in again? [Y/n] ")
	ans, err := e.line()
	if a := strings.ToLower(ans); err != nil || (a != "" && a != "y" && a != "yes") {
		return &exitErr{exitUsage, `the admin session has expired; run "obs-cli admin login"`}
	}
	return e.adminLogin(ctx, adminLoginOpts{url: adminURL, replace: true})
}

// checkAdminURL refuses to send the admin key in clear text over a network:
// plain http is only for a loopback host (the port-forward or in-container
// case); anything else must be https.
func checkAdminURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return usageErrorf("the admin URL %q is not a URL like %s", raw, defaultAdminURL)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return usageErrorf("the admin URL %q: refusing to send the admin key over plain http to a non-loopback host; use https, or a port-forward to 127.0.0.1", raw)
	}
	return usageErrorf("the admin URL %q: scheme must be http (loopback only) or https", raw)
}

func newTab(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0) }

func fmtTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func setupAdminVaultAdd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	desc := fs.String("description", "", "what belongs in this vault; agents choose where to write by it")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a vault name"); err != nil {
			return err
		}
		resp, err := c.client.VaultAdd(ctx, api.AdminVaultRequest{Name: args[0], Description: *desc})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "vault %s added (%s)\n", resp.Name, resp.Dir)
		return nil
	}
}

func setupAdminVaultUpdate(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	desc := fs.String("description", "", "new description")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a vault name"); err != nil {
			return err
		}
		if !flagSet(fs, "description") {
			return usageErrorf("--description is required")
		}
		resp, err := c.client.VaultUpdate(ctx, api.AdminVaultRequest{Name: args[0], Description: *desc})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "vault %s updated\n", resp.Name)
		return nil
	}
}

func setupAdminVaultRemove(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	force := fs.Bool("force", false, "unbind the keys that are still bound to the vault")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a vault name"); err != nil {
			return err
		}
		resp, err := c.client.VaultRemove(ctx, api.AdminVaultRemoveRequest{Name: args[0], Force: *force})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "vault %s removed; its data stays in %s\n", resp.Name, resp.Dir)
		if len(resp.Unbound) > 0 {
			fmt.Fprintf(c.out, "unbound keys: %s\n", strings.Join(resp.Unbound, ", "))
		}
		return nil
	}
}

func setupAdminVaultList(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Vaults(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "VAULT\tSTATUS\tNOTES\tSIZE\tHEAD\tDIR\tDESCRIPTION")
		for _, s := range resp.Vaults {
			status, notes, size, head := "-", "-", "-", "-"
			if st := s.Status; st != nil {
				status = "ready"
				if !st.Ready {
					status = "not ready"
					if st.NotReady != "" {
						status += " (" + st.NotReady + ")"
					}
				}
				notes, size = fmt.Sprint(st.Notes), humanBytes(st.SizeBytes)
				if st.HeadCommit != "" {
					head = st.HeadCommit[:min(8, len(st.HeadCommit))]
					if st.HeadTime != nil {
						head += " " + st.HeadTime.UTC().Format("2006-01-02 15:04Z")
					}
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, status, notes, size, head, s.Dir, oneLine(s.Description))
		}
		return tw.Flush()
	}
}

func setupAdminUserAdd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a user name"); err != nil {
			return err
		}
		resp, err := c.client.UserAdd(ctx, api.AdminUserRequest{Name: args[0]})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "user %s added\n", resp.Name)
		return nil
	}
}

func setupAdminUserSet(disable bool) func(*flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
		return func(ctx context.Context, c *adminCtx, args []string) error {
			if err := needArgs(args, 1, 1, "a user name"); err != nil {
				return err
			}
			var resp api.AdminUser
			var err error
			word := "enabled"
			if disable {
				word = "disabled"
				resp, err = c.client.UserDisable(ctx, api.AdminUserRequest{Name: args[0]})
			} else {
				resp, err = c.client.UserEnable(ctx, api.AdminUserRequest{Name: args[0]})
			}
			if err != nil {
				return err
			}
			if c.json {
				return printJSON(c.out, resp)
			}
			fmt.Fprintf(c.out, "user %s %s\n", resp.Name, word)
			return nil
		}
	}
}

func setupAdminUserList(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Users(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "USER\tKEYS\tSTATUS")
		for _, u := range resp.Users {
			status := "active"
			if u.Disabled {
				status = "disabled"
			}
			fmt.Fprintf(tw, "%s\t%d\t%s\n", u.Name, u.Keys, status)
		}
		return tw.Flush()
	}
}

type keyFlags struct{ user, name *string }

func registerKeyFlags(fs *flag.FlagSet) keyFlags {
	return keyFlags{
		user: fs.String("user", "", "user the key belongs to"),
		name: fs.String("name", "", "key name (unique within the user)"),
	}
}

func (k keyFlags) check() error {
	if *k.user == "" || *k.name == "" {
		return usageErrorf("--user and --name are required")
	}
	return nil
}

func setupAdminKeyAdd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	kf := registerKeyFlags(fs)
	var vaults stringList
	fs.Var(&vaults, "vault", "vault the key is bound to (repeatable, at least one)")
	expires := fs.String("expires", "", "expiry, YYYY-MM-DD (default: never)")
	var write stringList
	fs.Var(&write, "write", "space the key may write in every --vault (repeatable; default: all)")
	readOnly := fs.Bool("read-only", false, "make the key read-only in every --vault")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
			return err
		}
		if err := kf.check(); err != nil {
			return err
		}
		if len(vaults) == 0 {
			return usageErrorf("at least one --vault is required")
		}
		if len(write) > 0 && *readOnly {
			return usageErrorf("--write and --read-only are mutually exclusive")
		}
		var scope *[]string
		switch {
		case *readOnly:
			scope = &[]string{}
		case len(write) > 0:
			w := []string(write)
			scope = &w
		}
		resp, err := c.client.KeyAdd(ctx, api.AdminKeyAddRequest{User: *kf.user, Name: *kf.name, Vaults: vaults, Expires: *expires, WriteSpaces: scope})
		if err != nil {
			return err
		}
		if c.json {
			if err := printJSON(c.out, resp); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(c.out, "key:     %s\nuser:    %s\nname:    %s\nvaults:  %s\nexpires: %s\n",
				resp.Token, resp.User, resp.Name, keyVaultsLabel(resp.AdminKey), fmtTime(resp.Expires))
		}
		fmt.Fprintln(c.env.stderr, "warning: this key is shown once. The server keeps only its hash and cannot show it again; store it now.")
		return nil
	}
}

func setupAdminKeyBind(bind bool) func(*flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
		kf := registerKeyFlags(fs)
		vault := fs.String("vault", "", "vault to bind or unbind")
		return func(ctx context.Context, c *adminCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
				return err
			}
			if err := kf.check(); err != nil {
				return err
			}
			if *vault == "" {
				return usageErrorf("--vault is required")
			}
			req := api.AdminKeyBindRequest{User: *kf.user, Name: *kf.name, Vault: *vault}
			var resp api.AdminKey
			var err error
			if bind {
				resp, err = c.client.KeyBind(ctx, req)
			} else {
				resp, err = c.client.KeyUnbind(ctx, req)
			}
			if err != nil {
				return err
			}
			if c.json {
				return printJSON(c.out, resp)
			}
			fmt.Fprintf(c.out, "key %s/%s: vaults %s\n", resp.User, resp.Name, keyVaultsLabel(resp))
			return nil
		}
	}
}

// keyVaultsLabel lists a key's vaults, each with its write scope when limited:
// "a (write: x,y),b (read-only),c".
func keyVaultsLabel(k api.AdminKey) string {
	parts := make([]string, len(k.Vaults))
	for i, v := range k.Vaults {
		parts[i] = v
		if ws, ok := k.WriteSpaces[v]; ok {
			if len(ws) == 0 {
				parts[i] += " (read-only)"
			} else {
				parts[i] += " (write: " + strings.Join(ws, ",") + ")"
			}
		}
	}
	return strings.Join(parts, ",")
}

func setupAdminKeyScope(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	kf := registerKeyFlags(fs)
	vault := fs.String("vault", "", "vault the limit applies to")
	var write stringList
	fs.Var(&write, "write", "space the key may write (repeatable)")
	readOnly := fs.Bool("read-only", false, "make the key read-only in the vault")
	anySpace := fs.Bool("any", false, "lift the limit: the key may write every space the rules allow")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
			return err
		}
		if err := kf.check(); err != nil {
			return err
		}
		if *vault == "" {
			return usageErrorf("--vault is required")
		}
		forms := 0
		for _, set := range []bool{len(write) > 0, *readOnly, *anySpace} {
			if set {
				forms++
			}
		}
		if forms != 1 {
			return usageErrorf("give exactly one of --write SPACE (repeatable), --read-only, --any")
		}
		var scope *[]string
		switch {
		case *readOnly:
			scope = &[]string{}
		case len(write) > 0:
			w := []string(write)
			scope = &w
		}
		resp, err := c.client.KeyScope(ctx, api.AdminKeyScopeRequest{User: *kf.user, Name: *kf.name, Vault: *vault, WriteSpaces: scope})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "key %s/%s: vaults %s\n", resp.User, resp.Name, keyVaultsLabel(resp))
		return nil
	}
}

func setupAdminKeyRevoke(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	kf := registerKeyFlags(fs)
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
			return err
		}
		if err := kf.check(); err != nil {
			return err
		}
		resp, err := c.client.KeyRevoke(ctx, api.AdminKeyRevokeRequest{User: *kf.user, Name: *kf.name})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "key %s/%s revoked\n", resp.User, resp.Name)
		return nil
	}
}

func setupAdminKeyList(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Keys(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "USER\tKEY\tVAULTS\tEXPIRES\tSTATUS")
		for _, k := range resp.Keys {
			status := "active"
			switch {
			case k.Expired:
				status = "expired"
			case k.UserDisabled:
				status = "user disabled"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", k.User, k.Name, keyVaultsLabel(k), fmtTime(k.Expires), status)
		}
		return tw.Flush()
	}
}

func setupAdminAudit(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	limit := fs.Int("limit", 50, "number of entries")
	before := fs.Int64("before", 0, "list entries older than this id (paging)")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.AuditBefore(ctx, *limit, *before)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "ID\tTIME\tADMIN\tOP\tTARGET\tSOURCE")
		for _, a := range resp.Entries {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", a.ID, a.Time.UTC().Format("2006-01-02 15:04:05Z"), a.Admin, a.Op, a.Target, a.Source)
		}
		return tw.Flush()
	}
}
