package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// The rename check renames notes in a copy of the vault through Obsidian and
// through obs-srv, then compares how each side rewrote the links in the
// notes that pointed at them. It writes, so it only ever talks to separate
// copies of the vault, never to the vault that the rest of the run reads.

// CopyAPI is the part of obs-srv that the copy checks use on the copy.
type CopyAPI interface {
	Ls(ctx context.Context, req api.LsRequest) (api.LsResponse, error)
	Read(ctx context.Context, req api.ReadRequest) (api.ReadResponse, error)
	Backlinks(ctx context.Context, req api.LinksRequest) (api.LinksResponse, error)
	Apply(ctx context.Context, req api.ApplyRequest) (api.ApplyResponse, error)
	Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error)
	BaseQuery(ctx context.Context, req api.BaseQueryRequest) (api.BaseQueryResponse, error)
	Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error)
}

// renameSettle is how long to wait after a rename before reading, so that
// Obsidian can finish rewriting links. Tests set it to zero.
var renameSettle = 2 * time.Second

// RenameNote is one renamed note.
type RenameNote struct {
	Old     string   `json:"old"`
	New     string   `json:"new"`
	Sources []string `json:"sources,omitempty"` // notes that linked to Old, as recorded on the copy
	Skipped string   `json:"skipped,omitempty"`
}

// RenameReport describes the rename check.
type RenameReport struct {
	Requested  int          `json:"requested"`
	Candidates int          `json:"candidates"` // notes with at least two backlink sources
	Notes      []RenameNote `json:"notes,omitempty"`
	Aborted    string       `json:"aborted,omitempty"`
}

func normURL(u string) string { return strings.ToLower(strings.TrimRight(strings.TrimSpace(u), "/")) }

// copyModeOn reports whether any copy check is requested.
func copyModeOn(cfg config) bool {
	return cfg.RenameCheck > 0 || len(cfg.CopyChecks) > 0 || cfg.CopyVault != "" || cfg.CopyURL != ""
}

// checkRenameConfig refuses a configuration in which the copy checks (rename
// included) could touch the vault that is compared.
func checkRenameConfig(cfg config) error {
	if !copyModeOn(cfg) {
		return nil
	}
	for _, n := range cfg.CopyChecks {
		if !slices.Contains(copyCheckNames, n) {
			return fmt.Errorf("unknown copy check %q (known: %s)", n, strings.Join(copyCheckNames, ", "))
		}
	}
	switch {
	case cfg.CopyVault == "":
		return errors.New("copy checks need --obsidian-copy-vault")
	case cfg.CopyURL == "":
		return errors.New("copy checks need --copy-obs-url")
	case cfg.CopyTokenFile == "":
		return errors.New("copy checks need --copy-token-file")
	case strings.EqualFold(strings.TrimSpace(cfg.CopyVault), strings.TrimSpace(cfg.Vault)):
		return errors.New("refusing to write: --obsidian-copy-vault is the same vault as --obsidian-vault")
	case normURL(cfg.CopyURL) == normURL(cfg.ObsURL):
		return errors.New("refusing to write: --copy-obs-url is the same server as --obs-url")
	}
	return nil
}

func renamedPath(p string) string {
	dir, base := path.Split(p)
	return dir + strings.TrimSuffix(base, path.Ext(base)) + "-renamed" + path.Ext(base)
}

// pickRenameNotes returns up to n notes with at least two distinct backlink
// sources, spread deterministically over the sorted candidates (every k-th),
// and the number of candidates. keep filters the candidates.
func pickRenameNotes(results []api.ReadResult, n int, keep func(string) bool) ([]string, int) {
	known := map[string]string{} // lower path -> path of notes
	for _, r := range results {
		known[strings.ToLower(r.Path)] = r.Path
	}
	sources := map[string]map[string]bool{}
	for _, r := range results {
		for _, l := range r.Outlinks {
			if l.Resolution != api.ResolvedKind || l.Resolved == "" || strings.EqualFold(l.Resolved, r.Path) {
				continue
			}
			t := strings.ToLower(l.Resolved)
			if _, ok := known[t]; !ok {
				continue
			}
			if sources[t] == nil {
				sources[t] = map[string]bool{}
			}
			sources[t][strings.ToLower(r.Path)] = true
		}
	}
	var cands []string
	for t, s := range sources {
		p := known[t]
		if len(s) >= 2 && keep(p) && known[strings.ToLower(renamedPath(p))] == "" {
			cands = append(cands, p)
		}
	}
	sort.Strings(cands)
	if n <= 0 || len(cands) == 0 {
		return nil, len(cands)
	}
	k := max(1, len(cands)/n)
	var picked []string
	for i := 0; i < len(cands) && len(picked) < n; i += k {
		picked = append(picked, cands[i])
	}
	return picked, len(cands)
}

func trimNewlines(s string) string {
	return strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// renameCheck runs the check against the copies and records one item per
// source note. Problems that stop the check are put in the report; only a
// configuration problem is returned as an error.
func (c *comparer) renameCheck(ctx context.Context, cfg config, r Runner, cp CopyAPI) error {
	if err := checkRenameConfig(cfg); err != nil {
		return err
	}
	rep := &RenameReport{Requested: cfg.RenameCheck}
	c.res.Rename = rep
	abort := func(format string, args ...any) error {
		rep.Aborted = fmt.Sprintf(format, args...)
		c.res.Errors = append(c.res.Errors, CategoryError{Category: CatRename, Error: rep.Aborted})
		return nil
	}

	ls, err := cp.Ls(ctx, api.LsRequest{})
	if err != nil {
		return abort("copy obs-srv ls: %v", err)
	}
	var notePaths []string
	for _, e := range ls.Entries {
		if e.IsNote {
			notePaths = append(notePaths, e.Path)
		}
	}
	var results []api.ReadResult
	for i := 0; i < len(notePaths); i += readBatch {
		resp, err := cp.Read(ctx, api.ReadRequest{Paths: notePaths[i:min(i+readBatch, len(notePaths))]})
		if err != nil {
			return abort("copy obs-srv read: %v", err)
		}
		results = append(results, resp.Results...)
	}
	picked, cands := pickRenameNotes(results, cfg.RenameCheck, func(p string) bool { return c.scope(p) == scopeMain })
	rep.Candidates = cands

	for _, old := range picked {
		note := RenameNote{Old: old, New: renamedPath(old)}
		bl, err := cp.Backlinks(ctx, api.LinksRequest{Path: old})
		if err != nil {
			return abort("copy obs-srv backlinks of %s: %v", old, err)
		}
		note.Sources = backlinkSources(bl.Links, old)
		if len(note.Sources) < 2 {
			note.Skipped = "fewer than two backlink sources on the copy"
			rep.Notes = append(rep.Notes, note)
			continue
		}
		rd, err := cp.Read(ctx, api.ReadRequest{Paths: []string{old}})
		if err != nil || len(rd.Results) != 1 {
			return abort("copy obs-srv read %s before rename: %v", old, err)
		}
		sha := rd.Results[0].SHA256

		// Both renames must succeed; after a failure the two copies differ, so
		// the check stops.
		if _, err := r.Run(ctx, cfg.Bin, "vault="+cfg.CopyVault, "move", "path="+old, "to="+note.New); err != nil {
			rep.Notes = append(rep.Notes, note)
			return abort("Obsidian move %s: %v", old, err)
		}
		ap := api.ApplyRequest{
			Ops:    []api.Op{{Op: api.OpMove, Path: old, To: note.New, SHA256: &sha}},
			Reason: "rename check",
			Flags:  map[string]bool{"allow_mine": true},
		}
		if _, err := cp.Apply(ctx, ap); err != nil {
			rep.Notes = append(rep.Notes, note)
			return abort("obs-srv mv %s (Obsidian already renamed it): %v", old, err)
		}
		rep.Notes = append(rep.Notes, note)
		if err := sleepCtx(ctx, renameSettle); err != nil {
			return abort("interrupted: %v", err)
		}
		for _, src := range note.Sources {
			c.compareRenamedSource(ctx, cfg, r, cp, old, src)
		}
	}
	return nil
}

// backlinkSources returns the distinct notes that link to target, other than
// the target itself, sorted.
func backlinkSources(links []api.Link, target string) []string {
	seen := map[string]string{}
	for _, l := range links {
		if l.Source != "" && !strings.EqualFold(l.Source, target) {
			seen[strings.ToLower(l.Source)] = l.Source
		}
	}
	out := make([]string, 0, len(seen))
	for _, s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// compareRenamedSource reads one source note from both copies and records
// whether the two sides rewrote its links identically.
func (c *comparer) compareRenamedSource(ctx context.Context, cfg config, r Runner, cp CopyAPI, old, src string) {
	it := Item{Category: CatRename, Scope: c.scope(src), Path: src, Raw: old, Class: ClassSame}
	obsText, oerr := r.Run(ctx, cfg.Bin, "vault="+cfg.CopyVault, "read", "path="+src)
	var srvText string
	var serr error
	if rd, err := cp.Read(ctx, api.ReadRequest{Paths: []string{src}}); err != nil {
		serr = err
	} else if len(rd.Results) != 1 {
		serr = errors.New("no result")
	} else if rd.Results[0].Truncated {
		serr = errors.New("obs-srv truncated the content")
	} else {
		srvText = rd.Results[0].Content
	}
	switch {
	case oerr != nil || serr != nil:
		it.Class = "read-error"
		it.Detail = fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr)
	case trimNewlines(obsText) != trimNewlines(srvText):
		it.Class = "different"
		it.Detail = "content differs after renaming " + old
		it.Diff = unifiedDiff("obsidian", "obs-srv", trimNewlines(obsText), trimNewlines(srvText))
	}
	c.record(it)
}
