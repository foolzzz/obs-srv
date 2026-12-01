package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Commands for Obsidian Bases: bases, base:views, base:query.

func setupBases(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Bases(ctx, api.BasesRequest{})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatPaths(resp) })
	}
}

func setupBaseViews(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one .base path"); err != nil {
			return err
		}
		resp, err := c.client.BaseViews(ctx, api.BaseViewsRequest{Path: args[0]})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatBaseViews(resp) })
	}
}

func setupBaseQuery(fs *flag.FlagSet) runFunc {
	view := fs.String("view", "", "view name (default: the first view)")
	format := fs.String("format", "table", "output format: table, tsv or paths")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one .base path"); err != nil {
			return err
		}
		switch *format {
		case "table", "tsv", "paths":
		default:
			return usageErrorf("unknown --format %q (use table, tsv or paths)", *format)
		}
		resp, err := c.client.BaseQuery(ctx, api.BaseQueryRequest{Path: args[0], View: *view})
		if err != nil {
			return err
		}
		return emit(c, resp, func() string { return formatBaseQuery(resp, *format) })
	}
}

func formatBaseViews(r api.BaseViewsResponse) string {
	if len(r.Views) == 0 {
		return "no views\n"
	}
	width := 0
	for _, v := range r.Views {
		width = max(width, utf8.RuneCountInString(v.Name))
	}
	var b strings.Builder
	for _, v := range r.Views {
		fmt.Fprintf(&b, "%s  %s\n", pad(v.Name, width), v.Type)
	}
	return b.String()
}

// cell flattens a value so that it stays on one line and in one column.
func cell(v any) string {
	s := ""
	if v != nil {
		s = fmt.Sprint(v)
	}
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\t' || r == '\n' || r == '\r' }), " ")
}

func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

func formatBaseQuery(r api.BaseQueryResponse, format string) string {
	var b strings.Builder
	switch format {
	case "paths":
		for _, row := range r.Rows {
			b.WriteString(row.Path + "\n")
		}
	case "tsv":
		b.WriteString(strings.Join(r.Columns, "\t") + "\n")
		for _, row := range r.Rows {
			vals := make([]string, len(r.Columns))
			for i, col := range r.Columns {
				vals[i] = cell(row.Values[col])
			}
			b.WriteString(strings.Join(vals, "\t") + "\n")
		}
	default:
		if len(r.Rows) == 0 {
			return "no rows\n"
		}
		header := append([]string{"path"}, r.Columns...)
		table := make([][]string, len(r.Rows))
		widths := make([]int, len(header))
		for i, h := range header {
			widths[i] = utf8.RuneCountInString(h)
		}
		for i, row := range r.Rows {
			line := make([]string, len(header))
			line[0] = row.Path
			for j, col := range r.Columns {
				line[j+1] = cell(row.Values[col])
			}
			for j, v := range line {
				widths[j] = max(widths[j], utf8.RuneCountInString(v))
			}
			table[i] = line
		}
		writeRow := func(cells []string) {
			for j, v := range cells {
				if j == len(cells)-1 {
					b.WriteString(v)
				} else {
					b.WriteString(pad(v, widths[j]) + "  ")
				}
			}
			b.WriteByte('\n')
		}
		writeRow(header)
		for _, line := range table {
			writeRow(line)
		}
	}
	return b.String()
}
