package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/config"
)

const adminPasswordUsage = "usage: obs-srv admin-password reset --name NAME [--config PATH] [--stdin]\n(the new password is read twice from the terminal, or one line from stdin with --stdin; PATH defaults to OBS_CONFIG, then /etc/obs-srv/config.yaml)"

// terminalPassword reads one line from the terminal without echo. A variable
// so that tests can stand in for the terminal.
var terminalPassword = func(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("the password is read from a terminal; use --stdin to pipe it in")
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

// adminPassword is the local recovery path for the admin login: it sets the
// password of an admin account (creating the account when it does not exist)
// and clears must_change_password. Like admin-key it runs where the config
// file is, under the same ownership check and config transaction; a running
// server picks the change up on its next poll and ends the account's sessions.
func adminPassword(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "reset" {
		return fmt.Errorf("%s", adminPasswordUsage)
	}
	fs := flag.NewFlagSet("admin-password reset", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "admin account name")
	cfgPath := fs.String("config", "", "config file to edit (default OBS_CONFIG)")
	fromStdin := fs.Bool("stdin", false, "read the new password as one line from stdin")
	if err := fs.Parse(args[1:]); err != nil {
		return fmt.Errorf("%v\n%s", err, adminPasswordUsage)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q\n%s", fs.Arg(0), adminPasswordUsage)
	}
	if !config.ValidName(*name) {
		return fmt.Errorf("admin-password: --name is required (letters, digits, '.', '_' and '-', 1 to 64 characters)")
	}
	var cfg *config.Config
	var err error
	if *cfgPath != "" {
		cfg, err = config.LoadFile(*cfgPath)
	} else {
		cfg, err = config.Load()
	}
	if err != nil {
		return err
	}
	if err := config.CheckOwner(cfg.ConfigFile); err != nil {
		return err
	}
	pw, err := newPassword(*fromStdin, stdin)
	if err != nil {
		return err
	}
	if err := config.CheckNewAdminPassword("", pw); err != nil {
		return fmt.Errorf("admin-password: %v", err)
	}
	hash, err := config.HashAdminPassword(pw)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	hist := admin.NewHistory(cfg.ConfigFile)
	created := true
	if _, err := cfg.TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		for i := range *a {
			if (*a)[i].Name == *name {
				(*a)[i].PasswordBcrypt, (*a)[i].MustChangePassword = hash, false
				created = false
				return nil
			}
		}
		*a = append(*a, config.AdminAccount{Name: *name, PasswordBcrypt: hash})
		return nil
	}, config.Steps{
		Ensure: func() error { return hist.Ensure(ctx) },
		Record: func() error {
			_, err := hist.Record(ctx, admin.LocalAuthor, "admin-password.reset", *name, admin.LocalAuthor)
			return err
		},
	}); err != nil {
		return err
	}
	config.RemoveInitialPassword(cfg.ConfigFile)
	verb := "reset the password of"
	if created {
		verb = "created"
	}
	fmt.Fprintf(stdout, "%s admin account %s; a running server applies it within 5 seconds and ends the account's sessions\n", verb, *name)
	return nil
}

// newPassword reads the new password: one line from stdin, or twice from the
// terminal.
func newPassword(fromStdin bool, stdin io.Reader) (string, error) {
	if fromStdin {
		line, err := bufio.NewReader(io.LimitReader(stdin, 4096)).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", fmt.Errorf("admin-password: no password on stdin")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	a, err := terminalPassword("New password: ")
	if err != nil {
		return "", err
	}
	b, err := terminalPassword("New password again: ")
	if err != nil {
		return "", err
	}
	if a != b {
		return "", errors.New("admin-password: the two passwords differ; nothing changed")
	}
	return a, nil
}
