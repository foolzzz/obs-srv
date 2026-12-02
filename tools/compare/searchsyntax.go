package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// CatSearchSyntax compares Obsidian search syntax queries: the sets of notes
// that Obsidian's search and obs-srv's obsidian search mode return.
const CatSearchSyntax = "search-syntax"

// maxListed is how many paths of each side's exclusive hits a result keeps.
const maxListed = 20

// SyntaxResult is the outcome of one search-syntax query on the main vault.
type SyntaxResult struct {
	Query         string   `json:"query"`
	ObsidianCount int      `json:"obsidian_count"`
	SrvCount      int      `json:"obs_srv_count"`
	Both          int      `json:"both"`
	Same          bool     `json:"same"`
	Over200       bool     `json:"over_200,omitempty"` // not scored: obs-srv returns at most 200 hits
	SrvTotal      int      `json:"obs_srv_total"`
	OnlyObsidian  []string `json:"only_obsidian,omitempty"` // first maxListed
	OnlyObsSrv    []string `json:"only_obs_srv,omitempty"`  // first maxListed
	Error         string   `json:"error,omitempty"`
}

// readSyntaxQueries reads one query per line; empty lines and lines starting
// with # are skipped.
func readSyntaxQueries(file string) ([]string, error) {
	qs, err := readQueries(file)
	if err != nil {
		return nil, err
	}
	out := qs[:0]
	for _, q := range qs {
		if !strings.HasPrefix(q, "#") {
			out = append(out, q)
		}
	}
	return out, nil
}

// diffSets splits two path lists, compared case-insensitively, into the count
// of common paths and the sorted exclusive paths of each side (original spelling).
func diffSets(obs, srv []string) (both int, onlyObs, onlySrv []string) {
	o, s := map[string]string{}, map[string]string{}
	for _, p := range obs {
		o[strings.ToLower(p)] = p
	}
	for _, p := range srv {
		s[strings.ToLower(p)] = p
	}
	for k, p := range o {
		if _, ok := s[k]; ok {
			both++
		} else {
			onlyObs = append(onlyObs, p)
		}
	}
	for k, p := range s {
		if _, ok := o[k]; !ok {
			onlySrv = append(onlySrv, p)
		}
	}
	sort.Strings(onlyObs)
	sort.Strings(onlySrv)
	return both, onlyObs, onlySrv
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// searchSyntaxMain runs every query on the main vault in Obsidian and in
// obs-srv (mode obsidian, all spaces) and compares the sets of markdown paths.
// Only queries with at most recallMax Obsidian paths are scored.
func (c *comparer) searchSyntaxMain(ctx context.Context, r Runner, srv SrvAPI, cfg config, spaces []string, queries []string) {
	for _, q := range queries {
		if ctx.Err() != nil {
			return
		}
		res := SyntaxResult{Query: q}
		out, err := r.Run(ctx, cfg.Bin, "vault="+cfg.Vault, "search", "query="+q, "limit="+strconv.Itoa(obsSearchLimit), "format=json")
		var resp api.SearchResponse
		if err == nil {
			resp, err = srv.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: q, Limit: recallMax, Spaces: spaces})
		}
		if err != nil {
			res.Error = err.Error()
			c.res.SearchSyntax = append(c.res.SearchSyntax, res)
			continue
		}
		obsPaths := parseSearchOutput(out) // markdown paths only
		srvPaths := make([]string, 0, len(resp.Hits))
		for _, h := range resp.Hits {
			srvPaths = append(srvPaths, h.Path)
		}
		both, onlyObs, onlySrv := diffSets(obsPaths, srvPaths)
		res.ObsidianCount, res.SrvCount, res.Both, res.SrvTotal = len(obsPaths), len(srvPaths), both, resp.Total
		res.Same = len(onlyObs) == 0 && len(onlySrv) == 0
		res.OnlyObsidian, res.OnlyObsSrv = firstN(onlyObs, maxListed), firstN(onlySrv, maxListed)
		if len(obsPaths) > recallMax {
			res.Over200 = true
		} else {
			it := Item{Category: CatSearchSyntax, Scope: scopeMain, Path: q, Class: ClassSame}
			if !res.Same {
				it.Class = ClassCopyDifferent
				it.Detail = fmt.Sprintf("%d in Obsidian, %d in obs-srv, %d in both", len(obsPaths), len(srvPaths), both)
				it.OnlyObsidian, it.OnlyObsSrv = res.OnlyObsidian, res.OnlyObsSrv
			}
			c.record(it)
		}
		c.res.SearchSyntax = append(c.res.SearchSyntax, res)
	}
}

// ---- copy check ----

//go:embed testdata/search_syntax.txt
var searchSyntaxData string

// searchSettle is the wait for Obsidian to index the fixtures; tests set it to zero.
var searchSettle = 2 * time.Second

type syntaxFixture struct{ File, Content string }

// parseSearchSyntax parses the fixture and query definitions.
func parseSearchSyntax(data string) (fixtures []syntaxFixture, queries []string, err error) {
	for i, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ": ")
		if !ok {
			return nil, nil, fmt.Errorf("search_syntax line %d: no \": \" separator", i+1)
		}
		if key == "query" {
			queries = append(queries, val)
			continue
		}
		content, uerr := strconv.Unquote(val)
		if uerr != nil {
			return nil, nil, fmt.Errorf("search_syntax line %d: %w", i+1, uerr)
		}
		fixtures = append(fixtures, syntaxFixture{File: key, Content: content})
	}
	if len(fixtures) == 0 || len(queries) == 0 {
		return nil, nil, errors.New("search_syntax has no fixtures or no queries")
	}
	return fixtures, queries, nil
}

// baseNames reduces paths under dir (case-insensitive prefix) to file names.
func baseNames(paths []string, dir string) []string {
	prefix := strings.ToLower(dir) + "/"
	var out []string
	for _, p := range paths {
		if strings.HasPrefix(strings.ToLower(p), prefix) {
			out = append(out, path.Base(p))
		}
	}
	return out
}

func (e *copyEnv) searchSyntax(ctx context.Context) error {
	const check = CatSearchSyntax
	fixtures, queries, err := parseSearchSyntax(searchSyntaxData)
	if err != nil {
		return err
	}
	dir := path.Join(fixtureRoot, check)
	queries = append(queries, "path:"+dir)
	for _, f := range fixtures {
		p := path.Join(dir, f.File)
		if err := e.writeBoth(ctx, p, f.Content); err != nil {
			e.record(check, p, "fixture", ClassCopyError, err.Error(), "")
			return nil
		}
	}
	// Restrict obs-srv to the space(s) holding the fixtures.
	var spaces []string
	if ls, err := e.cp.Ls(ctx, api.LsRequest{Glob: dir + "/**"}); err == nil {
		seen := map[string]bool{}
		for _, m := range ls.Entries {
			if m.Space != "" && !seen[m.Space] {
				seen[m.Space] = true
				spaces = append(spaces, m.Space)
			}
		}
		sort.Strings(spaces)
	}
	if err := sleepCtx(ctx, searchSettle); err != nil {
		return err
	}
	for _, q := range queries {
		if err := ctx.Err(); err != nil {
			return err
		}
		e.compareSyntaxQuery(ctx, check, dir, q, spaces)
	}
	return nil
}

func (e *copyEnv) compareSyntaxQuery(ctx context.Context, check, dir, q string, spaces []string) {
	out, oerr := e.obs(ctx, "search", "query="+q, "limit="+strconv.Itoa(obsSearchLimit), "format=json")
	var resp api.SearchResponse
	var serr error
	resp, serr = e.cp.Search(ctx, api.SearchRequest{Mode: api.SearchObsidian, Query: q, Limit: recallMax, Spaces: spaces})
	if oerr != nil || serr != nil {
		e.c.record(Item{Category: copyCategory(check), Scope: scopeMain, Path: dir, Raw: q, Class: ClassCopyError, Detail: fmt.Sprintf("obsidian: %v; obs-srv: %v", oerr, serr)})
		return
	}
	obsAll := parseSearchOutput(out)
	if len(obsAll) >= obsSearchLimit {
		e.c.res.Notices = append(e.c.res.Notices, fmt.Sprintf("%s: Obsidian returned %d paths for %q; the fixtures may be cut off", copyCategory(check), len(obsAll), q))
	}
	srvPaths := make([]string, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		srvPaths = append(srvPaths, h.Path)
	}
	obsNames, srvNames := baseNames(obsAll, dir), baseNames(srvPaths, dir)
	both, onlyObs, onlySrv := diffSets(obsNames, srvNames)
	it := Item{Category: copyCategory(check), Scope: scopeMain, Path: dir, Raw: q, Class: ClassSame}
	if len(onlyObs) > 0 || len(onlySrv) > 0 {
		it.Class = ClassCopyDifferent
		it.Detail = fmt.Sprintf("%d in Obsidian, %d in obs-srv, %d in both", len(obsNames), len(srvNames), both)
		it.OnlyObsidian, it.OnlyObsSrv = onlyObs, onlySrv
	}
	e.c.record(it)
}
