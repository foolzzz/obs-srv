package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Read commands for Obsidian-parity data: outline, aliases, orphans,
// deadends, folders, properties, tasks.

// emit prints resp as JSON with --json, otherwise the human-readable text.
func emit(c *runCtx, resp any, text func() string) error {
	if c.json {
		return printJSON(c.out, resp)
	}
	_, err := io.WriteString(c.out, text())
	return err
}

func setupOutline(fs *flag.FlagSet) runFunc {
	from := fs.String("from", "", "source note for resolving link texts")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path or link"); err != nil {
			return err
		}
		resp, err := c.client.Outline(ctx, api.OutlineRequest{Path: args[0], From: *from})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatOutline(resp) })
	}
}

func setupAliases(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Aliases(ctx, api.AliasesRequest{Spaces: spaces})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatAliases(resp) })
	}
}

// setupGraph builds the orphans and deadends commands, which share flags.
func setupGraph(call func(*api.Client, context.Context, api.GraphRequest) (api.PathsResponse, error)) func(fs *flag.FlagSet) runFunc {
	return func(fs *flag.FlagSet) runFunc {
		var spaces stringList
		fs.Var(&spaces, "space", "restrict to a space (repeatable)")
		all := fs.Bool("all", false, "include non-markdown files")
		return func(ctx context.Context, c *runCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no arguments"); err != nil {
				return err
			}
			resp, err := call(c.client, ctx, api.GraphRequest{Spaces: spaces, All: *all})
			if err != nil {
				return err
			}
			return emit(c, resp, func() string { return formatPaths(resp) })
		}
	}
}

func setupOrphans(fs *flag.FlagSet) runFunc {
	return setupGraph((*api.Client).Orphans)(fs)
}

func setupDeadends(fs *flag.FlagSet) runFunc {
	return setupGraph((*api.Client).Deadends)(fs)
}

func setupFolders(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 1, "at most one prefix"); err != nil {
			return err
		}
		req := api.FoldersRequest{Spaces: spaces}
		if len(args) == 1 {
			req.Prefix = args[0]
		}
		resp, err := c.client.Folders(ctx, req)
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatFolders(resp) })
	}
}

func setupProperties(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	name := fs.String("name", "", "also list each note's value of this property")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Properties(ctx, api.PropertiesRequest{Spaces: spaces, Name: *name})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatProperties(resp) })
	}
}

func setupTasks(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	glob := fs.String("glob", "", "only notes whose path matches this doublestar glob")
	todo := fs.Bool("todo", false, "only open tasks")
	done := fs.Bool("done", false, "only completed tasks")
	limit := fs.Int("limit", 0, "maximum number of tasks (default 500, max 5000)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		if *todo && *done {
			return usageErrorf("--todo and --done cannot be combined")
		}
		req := api.TasksRequest{Spaces: spaces, PathGlob: *glob, Limit: *limit}
		switch {
		case *todo:
			req.Status = "todo"
		case *done:
			req.Status = "done"
		}
		resp, err := c.client.Tasks(ctx, req)
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatTasks(resp) })
	}
}

func formatOutline(r api.OutlineResponse) string {
	var b strings.Builder
	for _, h := range r.Headings {
		lvl := min(max(h.Level, 1), 6)
		fmt.Fprintf(&b, "%d: %s %s\n", h.Line, strings.Repeat("#", lvl), oneLine(h.Text))
	}
	return b.String()
}

func formatAliases(r api.AliasesResponse) string {
	var b strings.Builder
	for _, a := range r.Aliases {
		fmt.Fprintf(&b, "%s\t%s\n", oneLine(a.Alias), a.Path)
	}
	return b.String()
}

func formatPaths(r api.PathsResponse) string {
	var b strings.Builder
	for _, p := range r.Paths {
		b.WriteString(p)
		b.WriteByte('\n')
	}
	return b.String()
}

func formatFolders(r api.FoldersResponse) string {
	var b strings.Builder
	for _, f := range r.Folders {
		fmt.Fprintf(&b, "%s\tfiles=%d\tnotes=%d\n", f.Path, f.Files, f.Notes)
	}
	return b.String()
}

func formatProperties(r api.PropertiesResponse) string {
	var b strings.Builder
	for _, p := range r.Properties {
		fmt.Fprintf(&b, "%s\t%d\t%s\n", p.Name, p.Count, strings.Join(p.Types, ","))
	}
	if len(r.Values) > 0 {
		b.WriteByte('\n')
	}
	for _, v := range r.Values {
		enc, err := json.Marshal(v.Value)
		if err != nil {
			enc = []byte(fmt.Sprint(v.Value))
		}
		fmt.Fprintf(&b, "%s: %s\n", v.Path, enc)
	}
	return b.String()
}

func formatTasks(r api.TasksResponse) string {
	var b strings.Builder
	for _, t := range r.Tasks {
		fmt.Fprintf(&b, "%s:%d: [%s] %s\n", t.Path, t.Line, t.Status, oneLine(t.Text))
	}
	if r.Truncated {
		fmt.Fprintf(&b, "(showing %d of %d tasks; raise --limit to see more)\n", len(r.Tasks), r.Total)
	}
	return b.String()
}
