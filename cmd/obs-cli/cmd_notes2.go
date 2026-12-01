package main

import (
	"context"
	"flag"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Commands for prepend, word counts, templates and daily notes.

// localNow is the clock used for "today"; tests replace it.
var localNow = time.Now

// textInput returns the text given with --text, --file or stdin.
func textInput(c *runCtx, fs *flag.FlagSet, text, file string) (string, error) {
	if visited(fs, "text") && file != "" {
		return "", usageErrorf("--text and --file are mutually exclusive")
	}
	if visited(fs, "text") {
		return text, nil
	}
	return c.env.readInput(file)
}

func setupPrepend(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	text := fs.String("text", "", "text to insert")
	file := fs.String("file", "", "read the text from this file (default: stdin)")
	heading := fs.String("heading", "", "insert right after this heading line")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		req, err := wf.request(api.Op{Op: api.OpPrepend, Path: args[0], Heading: *heading})
		if err != nil {
			return err
		}
		if req.Ops[0].Text, err = textInput(c, fs, *text, *file); err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupWordCount(fs *flag.FlagSet) runFunc {
	words := fs.Bool("words", false, "print only the number of words")
	chars := fs.Bool("characters", false, "print only the number of characters")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path or link"); err != nil {
			return err
		}
		if *words && *chars {
			return usageErrorf("--words and --characters are mutually exclusive")
		}
		resp, err := c.client.WordCount(ctx, api.WordCountRequest{Path: args[0]})
		if err != nil {
			return err
		}
		switch {
		case c.json:
			return printJSON(c.out, resp)
		case *words:
			fmt.Fprintln(c.out, resp.Words)
		case *chars:
			fmt.Fprintln(c.out, resp.Characters)
		default:
			fmt.Fprintf(c.out, "words: %d\ncharacters: %d\n", resp.Words, resp.Characters)
		}
		return nil
	}
}

func setupTemplates(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Templates(ctx, api.TemplatesRequest{})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		for _, name := range resp.Templates {
			fmt.Fprintln(c.out, name)
		}
		return nil
	}
}

func setupTemplateRead(fs *flag.FlagSet) runFunc {
	resolve := fs.Bool("resolve", false, "replace {{title}}, {{date}}, {{time}} and their :FORMAT forms")
	title := fs.String("title", "", "value for {{title}} (with --resolve)")
	date := fs.String("date", "", "YYYY-MM-DD or RFC 3339 time for {{date}}/{{time}} (with --resolve; default now)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one template name"); err != nil {
			return err
		}
		resp, err := c.client.TemplateRead(ctx, api.TemplateReadRequest{Name: args[0], Resolve: *resolve, Title: *title, Date: *date})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, resp.Content)
		return nil
	}
}

func setupCreate(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	tmpl := fs.String("template", "", "template name (see templates) (required)")
	title := fs.String("title", "", "value for {{title}} (default: the file name without .md)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if strings.TrimSpace(*tmpl) == "" {
			return usageErrorf("--template is required")
		}
		p := args[0]
		if path.Ext(p) == "" {
			p += ".md"
		}
		t := *title
		if !visited(fs, "title") {
			t = strings.TrimSuffix(path.Base(p), ".md")
		}
		req, err := wf.request(api.Op{Op: api.OpWrite, Path: p, SHA256: new(string)})
		if err != nil {
			return err
		}
		tr, err := c.client.TemplateRead(ctx, api.TemplateReadRequest{Name: *tmpl, Resolve: true, Title: t})
		if err != nil {
			return err
		}
		req.Ops[0].Content = tr.Content
		return commitApply(ctx, c, req)
	}
}

// dailyDate returns the --date value, or today's date in the machine's local
// zone so the note matches what the user sees on their own clock.
func dailyDate(fs *flag.FlagSet, v string) string {
	if visited(fs, "date") && v != "" {
		return v
	}
	return localNow().Format("2006-01-02")
}

func setupDailyPath(fs *flag.FlagSet) runFunc {
	date := fs.String("date", "", "day as YYYY-MM-DD (default: today, local time)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Daily(ctx, api.DailyRequest{Date: dailyDate(fs, *date)})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprintln(c.out, resp.Path)
		return nil
	}
}

func setupDailyRead(fs *flag.FlagSet) runFunc {
	date := fs.String("date", "", "day as YYYY-MM-DD (default: today, local time)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		d, err := c.client.Daily(ctx, api.DailyRequest{Date: dailyDate(fs, *date)})
		if err != nil {
			return err
		}
		if !d.Exists {
			return api.Errorf(api.CodeNotFound, "daily note %s does not exist", d.Path)
		}
		resp, err := c.client.Read(ctx, api.ReadRequest{Paths: []string{d.Path}})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatRead(resp))
		return nil
	}
}

// setupDailyWrite builds daily:append and daily:prepend. When the note does
// not exist yet, the same batch first creates it from the daily template.
func setupDailyWrite(opName string) func(fs *flag.FlagSet) runFunc {
	return func(fs *flag.FlagSet) runFunc {
		wf := addWriteFlags(fs)
		text := fs.String("text", "", "text to add")
		file := fs.String("file", "", "read the text from this file (default: stdin)")
		heading := fs.String("heading", "", "target this heading")
		date := fs.String("date", "", "day as YYYY-MM-DD (default: today, local time)")
		return func(ctx context.Context, c *runCtx, args []string) error {
			if err := needArgs(args, 0, 0, "no arguments"); err != nil {
				return err
			}
			req, err := wf.request()
			if err != nil {
				return err
			}
			body, err := textInput(c, fs, *text, *file)
			if err != nil {
				return err
			}
			d, err := c.client.Daily(ctx, api.DailyRequest{Date: dailyDate(fs, *date)})
			if err != nil {
				return err
			}
			if !d.Exists {
				req.Ops = append(req.Ops, api.Op{Op: api.OpWrite, Path: d.Path, SHA256: new(string), Content: d.Template})
			}
			req.Ops = append(req.Ops, api.Op{Op: opName, Path: d.Path, Heading: *heading, Text: body})
			return commitApply(ctx, c, req)
		}
	}
}

var (
	setupDailyAppend  = setupDailyWrite(api.OpAppend)
	setupDailyPrepend = setupDailyWrite(api.OpPrepend)
)
