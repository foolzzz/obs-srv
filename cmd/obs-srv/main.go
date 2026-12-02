// Command obs-srv serves a Markdown vault over REST and MCP.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the container image has no zoneinfo; embed it for OBS_TZ

	"github.com/foolzzz/obs-srv/internal/app"
	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
)

// version is injected with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var args []string
	if len(os.Args) > 2 {
		args = os.Args[2:]
	}
	if err := run(cmd, os.Stdin, os.Stdout, args...); err != nil {
		fmt.Fprintln(os.Stderr, "obs-srv:", err)
		os.Exit(1)
	}
}

func run(cmd string, stdin io.Reader, stdout io.Writer, args ...string) error {
	switch cmd {
	case "serve":
		return serve()
	case "gen-token":
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		tok := base64.RawURLEncoding.EncodeToString(b[:])
		fmt.Fprintf(stdout, "token:  %s\nsha256: %s\n", tok, auth.HashToken(tok))
		return nil
	case "hash-token":
		raw, err := io.ReadAll(io.LimitReader(stdin, 4096))
		if err != nil {
			return err
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return fmt.Errorf("hash-token: no token on stdin")
		}
		fmt.Fprintln(stdout, auth.HashToken(tok))
		return nil
	case "seed":
		return seedCmd(args, stdout)
	case "check-config":
		return fmt.Errorf("check-config is gone: the server keeps its configuration in the catalog; check a seed file with `obs-srv seed check FILE`")
	case "admin-key":
		return adminKey(args, stdout)
	case "admin-password":
		return adminPassword(args, stdin, stdout)
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	default:
		return fmt.Errorf("unknown command %q (want serve, gen-token, hash-token, seed, admin-key, admin-password or version)", cmd)
	}
}

func serve() error {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, cfg, version)
}

const adminKeyUsage = "usage: obs-srv admin-key gen --name NAME [--expires 90d|YYYY-MM-DD] [--data-dir DIR]\n       obs-srv admin-key revoke --name NAME [--data-dir DIR]\n(DIR holds the catalog obs-srv.db; it defaults to OBS_DATA_DIR, then /data)"

// localBusyTimeout is how long a local command waits for the catalog's write
// lock.
const localBusyTimeout = time.Minute

// openCatalog opens the catalog of the data directory dir (default: from the
// environment) for a local command. The command must run as the owner of the
// catalog files: files another user (root) leaves there would lock the server
// out. On a new catalog with a seed waiting it refuses (the server imports
// seeds).
func openCatalog(ctx context.Context, dir string) (*catalog.Catalog, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if dir != "" {
		cfg.DataDir = dir
	}
	if err := catalog.CheckOwner(cfg.DataDir); err != nil {
		return nil, err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	// A local command waits longer for the write lock than the server: it is
	// the break-glass path (admin-key revoke) and must not give up while the
	// server is busy.
	cat, err := catalog.Open(ctx, catalog.Options{DataDir: cfg.DataDir, Logger: log, BusyTimeout: localBusyTimeout})
	if err != nil {
		return nil, err
	}
	if err := app.Bootstrap(ctx, cfg, cat, log, false, false); err != nil {
		cat.Close()
		return nil, err
	}
	return cat, nil
}

// adminKey is the only way to create or remove an admin key: it runs on the
// machine (or in the container) that holds the data directory and changes the
// catalog there; the admin interface cannot do it. The change and its audit
// row are one transaction, so a printed key or "revoked" is always on record.
// A running server applies it within a few seconds.
func adminKey(args []string, stdout io.Writer) error {
	if len(args) == 0 || (args[0] != "gen" && args[0] != "revoke") {
		return fmt.Errorf("%s", adminKeyUsage)
	}
	fs := flag.NewFlagSet("admin-key "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "admin key name")
	expires := fs.String("expires", "90d", "expiry: Nd (days from now, at most 365) or YYYY-MM-DD")
	dataDir := fs.String("data-dir", "", "data directory holding the catalog (default OBS_DATA_DIR)")
	if err := fs.Parse(args[1:]); err != nil {
		return fmt.Errorf("%v\n%s", err, adminKeyUsage)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), adminKeyUsage)
	}
	if !catalog.ValidName(*name) {
		return fmt.Errorf("admin-key: --name is required (letters, digits, '.', '_' and '-', 1 to 64 characters)")
	}
	var exp time.Time
	if args[0] == "gen" {
		var err error
		if exp, err = adminExpires(*expires, time.Now()); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cat, err := openCatalog(ctx, *dataDir)
	if err != nil {
		return err
	}
	defer cat.Close()
	if args[0] == "revoke" {
		if err := cat.RevokeAdminKey(ctx, catalog.Local, *name); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "revoked admin key %s\n", *name)
		return nil
	}
	key, hash, err := auth.NewKey()
	if err != nil {
		return err
	}
	if _, err := cat.PutAdminKey(ctx, catalog.Local, *name, hash, exp); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "key:     %s\nname:    %s\nexpires: %s\n", key, *name, exp.UTC().Format(time.RFC3339))
	fmt.Fprintln(stdout, "note: this key is shown once and cannot be recovered; the server stores only its hash. A running server accepts it within a few seconds.")
	return nil
}

// adminExpires turns "Nd" or a date into the expiry of an admin key.
func adminExpires(s string, now time.Time) (time.Time, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 {
			return time.Time{}, fmt.Errorf("--expires %q: want Nd with N >= 1, or YYYY-MM-DD", s)
		}
		if n > 365 {
			return time.Time{}, fmt.Errorf("--expires %q: an admin key lives at most 365 days", s)
		}
		return now.UTC().AddDate(0, 0, n), nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--expires %q: want Nd or YYYY-MM-DD", s)
	}
	if !t.After(now) {
		return time.Time{}, fmt.Errorf("--expires %q is in the past", s)
	}
	return t, nil
}

const seedUsage = "usage: obs-srv seed check FILE\n(checks FILE as the seed of an empty catalog in OBS_DATA_DIR, without writing anything)"

// seedCmd checks a seed file: every rule of the import, against the data
// directory of the environment, in a scratch catalog that is removed again.
func seedCmd(args []string, stdout io.Writer) error {
	if len(args) != 2 || args[0] != "check" {
		return fmt.Errorf("%s", seedUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	res, seed, err := catalog.CheckSeed(context.Background(), args[1], cfg.DataDir)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "ok: %d vaults, %d spaces, %d users, %d keys, %d admin keys, %d admin accounts\n",
		res.Vaults, res.Spaces, res.Users, res.Keys, res.AdminKeys, res.AdminAccounts)
	for _, st := range seed.Settings() {
		fmt.Fprintf(stdout, "note: %s is not imported; it is a process setting now, set %s=%q\n", st.Key, st.Env, st.Value)
	}
	return nil
}
