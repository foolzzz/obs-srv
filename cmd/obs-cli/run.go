package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Exit codes. 2 also covers vault_required (pass --vault). 3 tells agents to re-read the file and retry.
const (
	exitOK       = 0
	exitError    = 1
	exitUsage    = 2
	exitConflict = 3
	exitNotFound = 4
)

// usageError is a mistake in how the command was invoked.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usageErrorf(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// globalFlags are accepted before and after the subcommand name.
type globalFlags struct {
	profile string
	json    bool
	url     string
	apiKey  string
	vault   string
}

func (g *globalFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&g.profile, "profile", g.profile, "profile name from the config file")
	fs.BoolVar(&g.json, "json", g.json, "print the raw JSON response")
	fs.StringVar(&g.url, "url", g.url, "server URL (overrides OBS_URL)")
	fs.StringVar(&g.apiKey, "api-key", g.apiKey, "API key (discouraged: visible in process lists; prefer OBS_API_KEY or the config file)")
	fs.StringVar(&g.apiKey, "token", g.apiKey, "") // hidden alias of --api-key
	fs.StringVar(&g.vault, "vault", g.vault, "vault to work on (overrides OBS_VAULT)")
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// command is one subcommand. setup registers its flags on fs and returns the
// function that runs it with the positional arguments.
type command struct {
	name  string
	usage string
	help  string
	setup func(fs *flag.FlagSet) func(ctx context.Context, c *runCtx, args []string) error
	// local commands (login, logout) work on the config file and need no server.
	local bool
}

// runCtx is what a running subcommand needs.
type runCtx struct {
	env    *env
	client *api.Client // nil for local commands
	g      *globalFlags
	json   bool
	out    io.Writer
}

func run(ctx context.Context, e *env, args []string) int {
	g := &globalFlags{}
	gfs := flag.NewFlagSet("obs-cli", flag.ContinueOnError)
	gfs.SetOutput(io.Discard)
	g.register(gfs)
	rest, err := parseInterspersed(gfs, args, true)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(e.stdout, topUsage())
		return exitOK
	}
	if err != nil {
		return e.fail(err)
	}
	if len(rest) == 0 {
		fmt.Fprint(e.stderr, topUsage())
		return exitUsage
	}
	name := rest[0]
	if name == "help" || name == "-h" || name == "--help" {
		fmt.Fprint(e.stdout, topUsage())
		return exitOK
	}
	if name == "admin" {
		return runAdmin(ctx, e, g, rest[1:])
	}
	cmd := findCommand(name)
	if cmd == nil {
		return e.fail(usageErrorf("unknown command %q (run obs-cli help)", name))
	}

	fs := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	g.register(fs)
	do := cmd.setup(fs)
	pos, err := parseInterspersed(fs, rest[1:], false)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(e.stdout, "usage: obs-cli %s\n\n%s\n", cmd.usage, cmd.help)
		return exitOK
	}
	if err != nil {
		return e.fail(usageErrorf("%s: %v\nusage: obs-cli %s", cmd.name, err, cmd.usage))
	}

	rc := &runCtx{env: e, g: g, json: g.json, out: e.stdout}
	if !cmd.local {
		conn, err := e.resolveConnection(ctx, g)
		if errors.Is(err, errNotConfigured) {
			conn, err = e.firstRun(ctx, g)
		}
		if err != nil {
			return e.fail(err)
		}
		rc.client = &api.Client{BaseURL: conn.URL, Token: conn.APIKey, Vault: conn.Vault}
	}
	if err := do(ctx, rc, pos); err != nil {
		var ue *usageError
		if errors.As(err, &ue) {
			return e.fail(usageErrorf("%s: %s\nusage: obs-cli %s", cmd.name, ue.msg, cmd.usage))
		}
		return e.fail(err)
	}
	return exitOK
}

// parseInterspersed parses flags that may appear before, between and after
// positional arguments. Everything after a bare "--" is positional. When
// stopAtFirst is set, parsing stops at the first positional argument and the
// remainder (including it) is returned untouched, which is how global flags
// before the subcommand name are separated from the subcommand's own.
func parseInterspersed(fs *flag.FlagSet, args []string, stopAtFirst bool) ([]string, error) {
	var tail []string
	for i, a := range args {
		if a == "--" && !stopAtFirst {
			tail = args[i+1:]
			args = args[:i]
			break
		}
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if stopAtFirst {
			return append(rest, tail...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	return append(pos, tail...), nil
}

// fail prints the error and returns the matching exit code.
func (e *env) fail(err error) int {
	var xe *exitErr
	if errors.As(err, &xe) {
		if xe.msg != "" {
			fmt.Fprintf(e.stderr, "error: %s\n", xe.msg)
		}
		return xe.code
	}
	var ue *usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(e.stderr, "error: usage: %s\n", ue.msg)
		return exitUsage
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		fmt.Fprintf(e.stderr, "error: %s: %s\n", ae.Code, ae.Message)
		if ae.Details != nil && ae.Code != api.CodeVaultRequired {
			if b, merr := json.Marshal(ae.Details); merr == nil {
				fmt.Fprintf(e.stderr, "details: %s\n", b)
			}
		}
		switch ae.Code {
		case api.CodeVaultRequired:
			printVaultHint(e.stderr, ae)
			return exitUsage
		case api.CodeConflict:
			return exitConflict
		case api.CodeNotFound:
			return exitNotFound
		}
		return exitError
	}
	fmt.Fprintf(e.stderr, "error: %v\n", err)
	return exitError
}
