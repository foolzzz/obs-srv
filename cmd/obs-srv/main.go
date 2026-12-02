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
	_ "time/tzdata" // the container image has no zoneinfo; embed it for config.timezone

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/app"
	"github.com/foolzzz/obs-srv/internal/auth"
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
	case "admin-key":
		return adminKey(args, stdout)
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	default:
		return fmt.Errorf("unknown command %q (want serve, gen-token, hash-token, admin-key or version)", cmd)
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

const adminKeyUsage = "usage: obs-srv admin-key gen --name NAME [--expires 90d|YYYY-MM-DD]\n       obs-srv admin-key revoke --name NAME"

// adminKey is the only way to create or remove an admin key: it runs on the
// machine (or container) that holds the config file and edits that file; the
// admin interface cannot do it. A running server picks the change up on its
// next config poll (within 5 seconds).
func adminKey(args []string, stdout io.Writer) error {
	if len(args) == 0 || (args[0] != "gen" && args[0] != "revoke") {
		return fmt.Errorf("%s", adminKeyUsage)
	}
	fs := flag.NewFlagSet("admin-key "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "admin key name")
	expires := fs.String("expires", "90d", "expiry: Nd (days from now, at most 365) or YYYY-MM-DD")
	if err := fs.Parse(args[1:]); err != nil {
		return fmt.Errorf("%v\n%s", err, adminKeyUsage)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), adminKeyUsage)
	}
	if !config.ValidName(*name) {
		return fmt.Errorf("admin-key: --name is required (letters, digits, '.', '_' and '-', 1 to 64 characters)")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	hist := admin.NewHistory(cfg.ConfigFile)
	if err := hist.Ensure(ctx); err != nil {
		return err
	}
	var key, exp string
	var op string
	var ch config.Change
	if args[0] == "gen" {
		op = "admin-key.gen"
		if exp, err = adminExpires(*expires, time.Now()); err != nil {
			return err
		}
		var hash string
		if key, hash, err = auth.NewKey(); err != nil {
			return err
		}
		ch, err = cfg.EditAdmins(func(a *[]config.Admin) error {
			next := (*a)[:0:0]
			for _, e := range *a { // a new key with an existing name replaces it
				if e.Name != *name {
					next = append(next, e)
				}
			}
			*a = append(next, config.Admin{Name: *name, SHA256: hash, Expires: exp})
			return nil
		})
	} else {
		op = "admin-key.revoke"
		ch, err = cfg.EditAdmins(func(a *[]config.Admin) error {
			next := (*a)[:0:0]
			for _, e := range *a {
				if e.Name != *name {
					next = append(next, e)
				}
			}
			if len(next) == len(*a) {
				return fmt.Errorf("no admin key named %q", *name)
			}
			*a = next
			return nil
		})
	}
	if err != nil {
		return err
	}
	if _, err := hist.Record(ctx, admin.LocalAuthor, op, *name, admin.LocalAuthor); err != nil {
		if rerr := cfg.Restore(ch.Prev); rerr != nil {
			return fmt.Errorf("%w (and restoring the config file failed: %v)", err, rerr)
		}
		return err
	}
	if args[0] == "revoke" {
		fmt.Fprintf(stdout, "revoked admin key %s\n", *name)
		return nil
	}
	fmt.Fprintf(stdout, "key:     %s\nname:    %s\nexpires: %s\n", key, *name, exp)
	fmt.Fprintln(stdout, "note: this key is shown once and cannot be recovered; the server stores only its hash. A running server accepts it within 5 seconds.")
	return nil
}

// adminExpires turns "Nd" or a date into the value stored in the config file.
func adminExpires(s string, now time.Time) (string, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 {
			return "", fmt.Errorf("--expires %q: want Nd with N >= 1, or YYYY-MM-DD", s)
		}
		if n > 365 {
			return "", fmt.Errorf("--expires %q: an admin key lives at most 365 days", s)
		}
		return now.UTC().AddDate(0, 0, n).Format(time.RFC3339), nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return "", fmt.Errorf("--expires %q: want Nd or YYYY-MM-DD", s)
	}
	if !t.After(now) {
		return "", fmt.Errorf("--expires %q is in the past", s)
	}
	return s, nil
}
