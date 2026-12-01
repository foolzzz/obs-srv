package main

import (
	"context"
	"encoding/json"
	"flag"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Write commands for frontmatter properties and task status.

// parsePropValue converts the command-line text into the JSON value sent to
// the server according to --type.
func parsePropValue(typ, raw string) (any, error) {
	switch typ {
	case "", "text":
		return raw, nil
	case "number":
		n := json.Number(strings.TrimSpace(raw))
		if _, err := n.Float64(); err != nil {
			return nil, usageErrorf("--type number: %q is not a number", raw)
		}
		return n, nil
	case "boolean":
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, usageErrorf("--type boolean: want true or false, got %q", raw)
	case "list":
		items := []string{}
		if strings.TrimSpace(raw) != "" {
			for _, it := range strings.Split(raw, ",") {
				items = append(items, strings.TrimSpace(it))
			}
		}
		return items, nil
	}
	return nil, usageErrorf("--type must be text, number, boolean or list, got %q", typ)
}

func setupPropertySet(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	typ := fs.String("type", "", "value type: text (default), number, boolean or list (comma separated)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 3, 3, "<path> <name> <value>"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		if args[1] == "" {
			return usageErrorf("the property name must not be empty")
		}
		v, err := parsePropValue(*typ, args[2])
		if err != nil {
			return err
		}
		req, err := wf.request(api.Op{Op: api.OpPropSet, Path: args[0], SHA256: sha, Name: args[1], Value: v})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupPropertyRemove(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 2, 2, "<path> <name>"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		req, err := wf.request(api.Op{Op: api.OpPropRemove, Path: args[0], SHA256: sha, Name: args[1]})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupTask(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	line := fs.Int("line", 0, "1-based line of the task, as listed by tasks (required)")
	done := fs.Bool("done", false, "mark the task done ([x])")
	todo := fs.Bool("todo", false, "mark the task open ([ ])")
	status := fs.String("status", "", "set the status character (exactly one character)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		if *line < 1 {
			return usageErrorf("--line N (N >= 1) is required")
		}
		n := 0
		st := ""
		if *done {
			n++
			st = "x"
		}
		if *todo {
			n++
			st = " "
		}
		if visited(fs, "status") {
			n++
			st = *status
		}
		if n != 1 {
			return usageErrorf("give exactly one of --done, --todo or --status C")
		}
		if st == "" || len([]rune(st)) != 1 {
			return usageErrorf("--status wants exactly one character, got %q", st)
		}
		req, err := wf.request(api.Op{Op: api.OpTask, Path: args[0], SHA256: sha, Line: *line, Status: st})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}
