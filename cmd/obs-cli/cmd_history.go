package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Git history commands: history, history:read, history:diff, restore.

func setupHistory(fs *flag.FlagSet) runFunc {
	limit := fs.Int("limit", 0, "max commits (default 20, max 200)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		resp, err := c.client.History(ctx, api.HistoryRequest{Path: args[0], Limit: *limit})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatHistory(resp))
		return nil
	}
}

func setupHistoryRead(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 2, 2, "<path> <commit>"); err != nil {
			return err
		}
		resp, err := c.client.HistoryRead(ctx, api.HistoryReadRequest{Path: args[0], Commit: args[1]})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatHistoryRead(resp))
		return nil
	}
}

func setupHistoryDiff(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 2, 3, "<path> <from> [to]"); err != nil {
			return err
		}
		req := api.HistoryDiffRequest{Path: args[0], From: args[1]}
		if len(args) == 3 {
			req.To = args[2]
		}
		resp, err := c.client.HistoryDiff(ctx, req)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatHistoryDiff(resp))
		return nil
	}
}

func setupRestore(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the current file (required when the file exists)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 2, 2, "<path> <commit>"); err != nil {
			return err
		}
		if _, err := wf.request(); err != nil {
			return err
		}
		hist, err := c.client.HistoryRead(ctx, api.HistoryReadRequest{Path: args[0], Commit: args[1]})
		if err != nil {
			return err
		}
		targetPath := hist.Path
		if targetPath == "" {
			targetPath = args[0]
		}
		shaPtr := sha
		if *sha == "" {
			_, err := c.client.Read(ctx, api.ReadRequest{Paths: []string{targetPath}})
			switch {
			case err == nil:
				return usageErrorf("--sha is required when %q already exists", targetPath)
			case api.IsCode(err, api.CodeNotFound):
				empty := ""
				shaPtr = &empty
			default:
				return err
			}
		}
		op := api.Op{
			Op:      api.OpWrite,
			Path:    targetPath,
			SHA256:  shaPtr,
			Content: hist.Content,
		}
		req, err := wf.request(op)
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func formatHistory(r api.HistoryResponse) string {
	var b strings.Builder
	curPath := r.Path
	for _, e := range r.Entries {
		fmt.Fprintf(&b, "%s  %s  %s  %s  %s",
			shortHash(e.Hash),
			e.Time.Format("2006-01-02 15:04"),
			e.Author,
			e.Change,
			oneLine(e.Subject),
		)
		if e.OldPath != "" {
			fmt.Fprintf(&b, "  (%s -> %s)", e.OldPath, curPath)
			curPath = e.OldPath
		}
		b.WriteString("\n")
	}
	if len(r.Entries) == 0 {
		b.WriteString("no history\n")
	}
	return b.String()
}

func formatHistoryRead(r api.HistoryReadResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "== %s  commit=%s  sha256=%s ==\n", r.Path, r.Commit, r.SHA256)
	b.WriteString(r.Content)
	if r.Content != "" && !strings.HasSuffix(r.Content, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}

func formatHistoryDiff(r api.HistoryDiffResponse) string {
	if r.Diff == "" {
		return ""
	}
	if strings.HasSuffix(r.Diff, "\n") {
		return r.Diff
	}
	return r.Diff + "\n"
}
