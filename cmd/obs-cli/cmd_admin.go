package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// The admin interface: spaces, users and API keys. It talks to the server's
// loopback admin listener with an admin key, not with the key the other
// commands use: OBS_ADMIN_URL (default http://127.0.0.1:8081) and
// OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE.
const defaultAdminURL = "http://127.0.0.1:8081"

type adminCtx struct {
	env    *env
	client *api.AdminClient
	json   bool
	out    io.Writer
}

type adminCommand struct {
	name  string // "space add"
	usage string
	help  string
	setup func(fs *flag.FlagSet) func(ctx context.Context, c *adminCtx, args []string) error
}

var adminCommands = []adminCommand{
	{"space add", "admin space add <name> [--description D]", "Create a space (a directory, a git repository and an index of its own) and serve it at once.", setupAdminSpaceAdd},
	{"space update", "admin space update <name> --description D", "Change a space's description.", setupAdminSpaceUpdate},
	{"space remove", "admin space remove <name> [--force]", "Stop serving a space. Its data stays on disk. Refused while keys are bound to it, unless --force, which unbinds them.", setupAdminSpaceRemove},
	{"space list", "admin space list", "List the spaces.", setupAdminSpaceList},
	{"user add", "admin user add <name>", "Create a user (the git author of what its keys write).", setupAdminUserAdd},
	{"user disable", "admin user disable <name>", "Disable a user: its keys stop working at once.", setupAdminUserSet(true)},
	{"user enable", "admin user enable <name>", "Enable a disabled user.", setupAdminUserSet(false)},
	{"user list", "admin user list", "List the users.", setupAdminUserList},
	{"key add", "admin key add --user U --name N --space S [--space S]... [--expires YYYY-MM-DD]", "Create an API key for a user. The key is printed once.", setupAdminKeyAdd},
	{"key bind", "admin key bind --user U --name N --space S", "Bind a key to one more space.", setupAdminKeyBind(true)},
	{"key unbind", "admin key unbind --user U --name N --space S", "Remove a space from a key (it keeps at least one).", setupAdminKeyBind(false)},
	{"key revoke", "admin key revoke --user U --name N", "Delete a key: it stops working at once.", setupAdminKeyRevoke},
	{"key list", "admin key list", "List the keys (never the keys themselves or their hashes).", setupAdminKeyList},
	{"audit", "admin audit [--limit N]", "List the changes made through the admin interface, newest first.", setupAdminAudit},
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
		"\nConnection: OBS_ADMIN_URL (default " + defaultAdminURL + "), OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE (an admin key).\n" +
		"The admin interface listens on the server's loopback address only; run this inside the container or pod, or through kubectl port-forward.\n"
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
	token, err := e.adminToken()
	if err != nil {
		return e.fail(err)
	}
	adminURL := e.getenv("OBS_ADMIN_URL")
	if adminURL == "" {
		adminURL = defaultAdminURL
	}
	if err := checkAdminURL(adminURL); err != nil {
		return e.fail(err)
	}
	c := &adminCtx{env: e, client: &api.AdminClient{BaseURL: adminURL, Token: token}, json: *asJSON, out: e.stdout}
	if err := do(ctx, c, pos); err != nil {
		var ue *usageError
		if errors.As(err, &ue) {
			return e.fail(usageErrorf("admin %s: %s\nusage: obs-cli %s", cmd.name, ue.msg, cmd.usage))
		}
		return e.fail(err)
	}
	return exitOK
}

// checkAdminURL refuses to send the admin key in clear text over a network:
// plain http is only for a loopback host (the port-forward or in-container
// case); anything else must be https.
func checkAdminURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return usageErrorf("OBS_ADMIN_URL %q is not a URL like %s", raw, defaultAdminURL)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return usageErrorf("OBS_ADMIN_URL %q: refusing to send the admin key over plain http to a non-loopback host; use https, or a port-forward to 127.0.0.1", raw)
	}
	return usageErrorf("OBS_ADMIN_URL %q: scheme must be http (loopback only) or https", raw)
}

// adminToken reads the admin key from OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE.
func (e *env) adminToken() (string, error) {
	if t := strings.TrimSpace(e.getenv("OBS_ADMIN_KEY")); t != "" {
		return t, nil
	}
	if f := e.getenv("OBS_ADMIN_KEY_FILE"); f != "" {
		data, err := os.ReadFile(e.expandHome(f))
		if err != nil {
			return "", fmt.Errorf("read OBS_ADMIN_KEY_FILE: %w", err)
		}
		if t := strings.TrimSpace(string(data)); t != "" {
			return t, nil
		}
		return "", usageErrorf("OBS_ADMIN_KEY_FILE %s is empty", f)
	}
	return "", usageErrorf("no admin key: set OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE (create one with `obs-srv admin-key gen --name NAME` on the server)")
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

func setupAdminSpaceAdd(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	desc := fs.String("description", "", "what belongs in this space; agents choose where to write by it")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		resp, err := c.client.SpaceAdd(ctx, api.AdminSpaceRequest{Name: args[0], Description: *desc})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s added (%s)\n", resp.Name, resp.Dir)
		return nil
	}
}

func setupAdminSpaceUpdate(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	desc := fs.String("description", "", "new description")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		if !flagSet(fs, "description") {
			return usageErrorf("--description is required")
		}
		resp, err := c.client.SpaceUpdate(ctx, api.AdminSpaceRequest{Name: args[0], Description: *desc})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s updated\n", resp.Name)
		return nil
	}
}

func setupAdminSpaceRemove(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	force := fs.Bool("force", false, "unbind the keys that are still bound to the space")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 1, 1, "a space name"); err != nil {
			return err
		}
		resp, err := c.client.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Name: args[0], Force: *force})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintf(c.out, "space %s removed; its data stays in %s\n", resp.Name, resp.Dir)
		if len(resp.Unbound) > 0 {
			fmt.Fprintf(c.out, "unbound keys: %s\n", strings.Join(resp.Unbound, ", "))
		}
		return nil
	}
}

func setupAdminSpaceList(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Spaces(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "SPACE\tDIR\tDESCRIPTION")
		for _, s := range resp.Spaces {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, s.Dir, oneLine(s.Description))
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
			switch {
			case u.Disabled:
				status = "disabled"
			case u.Legacy:
				status = "active (legacy caller)"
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
	var spaces stringList
	fs.Var(&spaces, "space", "space the key is bound to (repeatable, at least one)")
	expires := fs.String("expires", "", "expiry, YYYY-MM-DD (default: never)")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
			return err
		}
		if err := kf.check(); err != nil {
			return err
		}
		if len(spaces) == 0 {
			return usageErrorf("at least one --space is required")
		}
		resp, err := c.client.KeyAdd(ctx, api.AdminKeyAddRequest{User: *kf.user, Name: *kf.name, Spaces: spaces, Expires: *expires})
		if err != nil {
			return err
		}
		if c.json {
			if err := printJSON(c.out, resp); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(c.out, "key:     %s\nuser:    %s\nname:    %s\nspaces:  %s\nexpires: %s\n",
				resp.Token, resp.User, resp.Name, strings.Join(resp.Spaces, ","), fmtTime(resp.Expires))
		}
		fmt.Fprintln(c.env.stderr, "warning: this key is shown once. The server keeps only its hash and cannot show it again; store it now.")
		return nil
	}
}

func setupAdminKeyBind(bind bool) func(*flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	return func(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
		kf := registerKeyFlags(fs)
		space := fs.String("space", "", "space to bind or unbind")
		return func(ctx context.Context, c *adminCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no positional arguments"); err != nil {
				return err
			}
			if err := kf.check(); err != nil {
				return err
			}
			if *space == "" {
				return usageErrorf("--space is required")
			}
			req := api.AdminKeyBindRequest{User: *kf.user, Name: *kf.name, Space: *space}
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
			fmt.Fprintf(c.out, "key %s/%s: spaces %s\n", resp.User, resp.Name, strings.Join(resp.Spaces, ","))
			return nil
		}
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
		fmt.Fprintln(tw, "USER\tKEY\tSPACES\tEXPIRES\tSTATUS")
		for _, k := range resp.Keys {
			status := "active"
			switch {
			case k.Expired:
				status = "expired"
			case k.UserDisabled:
				status = "user disabled"
			case k.Legacy:
				status = "active (legacy caller)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", k.User, k.Name, strings.Join(k.Spaces, ","), fmtTime(k.Expires), status)
		}
		return tw.Flush()
	}
}

func setupAdminAudit(fs *flag.FlagSet) func(context.Context, *adminCtx, []string) error {
	limit := fs.Int("limit", 50, "number of entries")
	return func(ctx context.Context, c *adminCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Audit(ctx, *limit)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		tw := newTab(c.out)
		fmt.Fprintln(tw, "TIME\tADMIN\tOP\tTARGET\tSOURCE")
		for _, a := range resp.Entries {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Time.UTC().Format("2006-01-02 15:04:05Z"), a.Admin, a.Op, a.Target, a.Source)
		}
		return tw.Flush()
	}
}
