package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Read-only comparisons of word counts, templates and the daily note path.

// now is the clock; tests replace it.
var now = time.Now

// templateTitle is the {{title}} value both sides resolve templates with.
const templateTitle = "Compare"

var (
	wordsLine = regexp.MustCompile(`(?mi)^\s*words:\s*(\d+)\s*$`)
	charsLine = regexp.MustCompile(`(?mi)^\s*characters:\s*(\d+)\s*$`)
)

// parseWordcount reads the two lines "words: N" and "characters: M".
func parseWordcount(out string) (words, chars int, err error) {
	w := wordsLine.FindStringSubmatch(out)
	ch := charsLine.FindStringSubmatch(out)
	if w == nil || ch == nil {
		return 0, 0, fmt.Errorf("unexpected wordcount output %q", clip(out, 120))
	}
	words, _ = strconv.Atoi(w[1])
	chars, _ = strconv.Atoi(ch[1])
	return words, chars, nil
}

// parseNameList returns the non-empty trimmed lines of a command's output.
func parseNameList(out string) []string {
	var names []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names
}

// parseDailyPath returns the path printed by daily:path.
func parseDailyPath(out string) (string, error) {
	names := parseNameList(out)
	if len(names) != 1 {
		return "", fmt.Errorf("unexpected daily:path output %q", clip(out, 120))
	}
	return names[0], nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// clockTime matches an HH:mm time of day.
var clockTime = regexp.MustCompile(`\b(?:[01]?\d|2[0-3]):[0-5]\d\b`)

// sameModuloMinute compares two texts line by line. Lines that differ only in
// an HH:mm time (both sides were rendered on either side of a minute boundary)
// do not count as a difference; tolerated says whether any such line occurred.
func sameModuloMinute(a, b string) (same, tolerated bool) {
	if a == b {
		return true, false
	}
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	if len(la) != len(lb) {
		return false, false
	}
	for i := range la {
		if la[i] == lb[i] {
			continue
		}
		if !clockTime.MatchString(la[i]) || !clockTime.MatchString(lb[i]) ||
			clockTime.ReplaceAllString(la[i], "HH:mm") != clockTime.ReplaceAllString(lb[i], "HH:mm") {
			return false, false
		}
		tolerated = true
	}
	return true, tolerated
}

// failCategory reports a category that could not be compared and makes sure it
// has a summary row.
func (c *comparer) failCategory(cat, msg string) {
	c.res.Errors = append(c.res.Errors, CategoryError{Category: cat, Error: msg})
	c.stat(cat, scopeMain)
}

// pickEvery returns up to n items spread over the (already sorted) list by
// taking every k-th, k = len/n. n <= 0 returns everything.
func pickEvery[T any](items []T, n int) []T {
	if n <= 0 || len(items) <= n {
		return items
	}
	k := max(1, len(items)/n)
	var out []T
	for i := 0; i < len(items) && len(out) < n; i += k {
		out = append(out, items[i])
	}
	return out
}

// compareReadB2 runs the read-only comparisons added after the first batch:
// word counts, templates, template contents and the daily note path.
func (c *comparer) compareReadB2(ctx context.Context, cfg config, r Runner, srv SrvAPI) error {
	if err := c.compareWordcount(ctx, cfg, r, srv); err != nil {
		return err
	}
	if err := c.compareTemplates(ctx, cfg, r, srv); err != nil {
		return err
	}
	return c.compareDailyPath(ctx, cfg, r, srv)
}

func (c *comparer) compareWordcount(ctx context.Context, cfg config, r Runner, srv SrvAPI) error {
	var paths []string
	for _, p := range c.both {
		if c.scope(p.Path) == scopeMain {
			paths = append(paths, p.Path)
		}
	}
	sort.Strings(paths)
	paths = pickEvery(paths, cfg.WordcountSamp)
	c.stat(CatWordcount, scopeMain)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		it := Item{Category: CatWordcount, Scope: scopeMain, Path: p, Class: ClassSame}
		out, oerr := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "wordcount", "path="+p)
		var ow, oc int
		if oerr == nil {
			ow, oc, oerr = parseWordcount(out)
		}
		resp, serr := srv.WordCount(ctx, api.WordCountRequest{Path: p})
		switch {
		case oerr != nil || serr != nil:
			it.Class = "error"
			it.Detail = fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr)
		case ow != resp.Words && oc != resp.Characters:
			it.Class = "different"
		case ow != resp.Words:
			it.Class = "different-words"
		case oc != resp.Characters:
			it.Class = "different-characters"
		}
		if it.Class == "different" || it.Class == "different-words" || it.Class == "different-characters" {
			it.Obsidian = fmt.Sprintf("words %d, characters %d", ow, oc)
			it.ObsSrv = fmt.Sprintf("words %d, characters %d", resp.Words, resp.Characters)
		}
		c.record(it)
	}
	return nil
}

func (c *comparer) compareTemplates(ctx context.Context, cfg config, r Runner, srv SrvAPI) error {
	out, oerr := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "templates")
	sresp, serr := srv.Templates(ctx, api.TemplatesRequest{})
	if err := ctx.Err(); err != nil {
		return err
	}
	if oerr != nil {
		c.failCategory(CatTemplates, "obsidian: "+oerr.Error())
	}
	if serr != nil {
		c.failCategory(CatTemplates, "obs-srv: "+serr.Error())
	}
	if oerr != nil || serr != nil {
		return nil
	}
	obsNames := parseNameList(out)
	c.stat(CatTemplates, scopeMain)
	c.comparePathSets(CatTemplates, obsNames, sresp.Templates, func(string) string { return scopeMain })

	// Template contents: every template both sides list.
	srvSet := map[string]string{}
	for _, n := range sresp.Templates {
		srvSet[strings.ToLower(n)] = n
	}
	var tolerated int
	c.stat(CatTemplateRead, scopeMain)
	for _, name := range obsNames {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := srvSet[strings.ToLower(name)]; !ok {
			continue
		}
		it := Item{Category: CatTemplateRead, Scope: scopeMain, Path: name, Class: ClassSame}
		ot, oerr := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "template:read", "name="+name, "resolve", "title="+templateTitle)
		resp, serr := srv.TemplateRead(ctx, api.TemplateReadRequest{Name: name, Resolve: true, Title: templateTitle})
		if oerr != nil || serr != nil {
			it.Class = "error"
			it.Detail = fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr)
			c.record(it)
			continue
		}
		a, b := trimOneNewline(ot), trimOneNewline(resp.Content)
		same, tol := sameModuloMinute(a, b)
		switch {
		case !same:
			it.Class = "different"
			it.Diff = unifiedDiff("obsidian", "obs-srv", a, b)
		case tol:
			tolerated++
		}
		c.record(it)
	}
	if tolerated > 0 {
		c.res.Notices = append(c.res.Notices, fmt.Sprintf("template-read: %d template(s) differed only in an HH:mm time (minute boundary) and were counted as same", tolerated))
	}
	return nil
}

func (c *comparer) compareDailyPath(ctx context.Context, cfg config, r Runner, srv SrvAPI) error {
	out, oerr := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "daily:path")
	var op string
	if oerr == nil {
		op, oerr = parseDailyPath(out)
	}
	day := now().Format("2006-01-02")
	resp, serr := srv.Daily(ctx, api.DailyRequest{Date: day})
	if err := ctx.Err(); err != nil {
		return err
	}
	if oerr != nil {
		c.failCategory(CatDailyPath, "obsidian: "+oerr.Error())
	}
	if serr != nil {
		c.failCategory(CatDailyPath, "obs-srv: "+serr.Error())
	}
	if oerr != nil || serr != nil {
		return nil
	}
	it := Item{Category: CatDailyPath, Scope: scopeMain, Path: op, Class: ClassSame}
	if op != resp.Path {
		it.Class, it.Obsidian, it.ObsSrv = "different", op, resp.Path
	}
	c.record(it)
	return nil
}

// trimOneNewline removes a single trailing line break and normalizes CRLF.
func trimOneNewline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSuffix(s, "\n")
}
