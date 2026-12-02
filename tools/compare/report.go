package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
)

const maxItemsPerCategory = 200

func rateText(s Stats) string {
	if r := s.Rate(); r >= 0 {
		return fmt.Sprintf("%.2f%%", r)
	}
	return "n/a"
}

// summaryTable renders the summary as aligned plain text.
func summaryTable(res *Result) string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "category\tscope\ttotal\tsame\tdifferent\trate")
	for _, s := range res.Summary {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%s\n", s.Category, s.Scope, s.Total, s.Same, s.Different(), rateText(s))
	}
	tw.Flush()
	return b.String()
}

func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "`", "'")
}

func writeReport(w io.Writer, res *Result) {
	fmt.Fprintf(w, "# obs-srv vs Obsidian comparison\n\nSpaces in scope (`main`): %s. Everything else is reported as `other`.\n\n", strings.Join(res.Spaces, ", "))
	fmt.Fprintln(w, "## Summary\n\n| category | scope | total | same | different | rate |\n|---|---|---|---|---|---|")
	for _, s := range res.Summary {
		fmt.Fprintf(w, "| %s | %s | %d | %d | %d | %s |\n", s.Category, s.Scope, s.Total, s.Same, s.Different(), rateText(s))
	}
	fmt.Fprintln(w, "\nFor search, total is the number of Obsidian hits over queries where Obsidian returned fewer than 30, and rate is the coverage by obs-srv's top 30 (ordering information). For search-recall, total is the number of Obsidian hits in the compared spaces over queries with at most 200 of them, and rate is the recall by obs-srv's top 200; larger queries are listed separately. property-names compares the whole vault and is reported under `main`. A category with total 0 and an entry under Errors could not be compared. The copy-* categories compare the notes that Obsidian and obs-srv produced from the same operation on separate vault copies.")

	if len(res.Errors) > 0 || len(res.Notices) > 0 {
		fmt.Fprint(w, "\n## Errors and notices\n\n")
		for _, e := range res.Errors {
			fmt.Fprintf(w, "- %s: %s\n", e.Category, mdEscape(e.Error))
		}
		for _, n := range res.Notices {
			fmt.Fprintf(w, "- %s\n", mdEscape(n))
		}
	}

	fmt.Fprint(w, "\n## Link classes\n\n")
	for _, s := range res.Summary {
		if s.Category != CatLinks || s.Total == 0 {
			continue
		}
		fmt.Fprintf(w, "- %s: %s\n", s.Scope, classCounts(s))
	}

	fmt.Fprintf(w, "\n## Frontmatter links\n\nLinks written inside YAML properties (obs-srv does not index them): %d.\n\n", len(res.FrontmatterLinks))
	for i, l := range res.FrontmatterLinks {
		if i >= maxItemsPerCategory {
			fmt.Fprintf(w, "- ... %d more in diff.json\n", len(res.FrontmatterLinks)-i)
			break
		}
		fmt.Fprintf(w, "- `%s` %s: `%s` -> %s\n", mdEscape(l.Path), mdEscape(l.Key), mdEscape(l.Original), destText(l.Dest))
	}

	var uncapped, capped []QueryResult
	for _, q := range res.Search {
		if q.Capped {
			capped = append(capped, q)
		} else {
			uncapped = append(uncapped, q)
		}
	}
	searchRows := func(qs []QueryResult) {
		for _, q := range qs {
			cov := "n/a"
			if q.Coverage >= 0 {
				cov = fmt.Sprintf("%.0f%%", 100*q.Coverage)
			}
			if q.Error != "" {
				cov = "error: " + mdEscape(q.Error)
			}
			fmt.Fprintf(w, "| %s | %d | %d | %d | %s |\n", mdEscape(q.Query), q.ObsidianCount, q.SrvCount, q.Both, cov)
		}
	}
	if len(uncapped) > 0 {
		fmt.Fprintln(w, "\n## Search\n\n| query | obsidian | obs-srv | both | coverage |\n|---|---|---|---|---|")
		searchRows(uncapped)
	}
	if len(capped) > 0 {
		fmt.Fprintln(w, "\n## Search: capped on both sides, ordering differs\n\nObsidian returned the maximum number of hits, so the overlap depends on ranking. This table is ordering information only and is not in the summary; recall is in the next section.\n\n| query | obsidian | obs-srv | both | overlap |\n|---|---|---|---|---|")
		searchRows(capped)
	}

	var scored, over []QueryResult
	for _, q := range res.Search {
		switch {
		case q.Error != "":
		case q.Over200:
			over = append(over, q)
		default:
			scored = append(scored, q)
		}
	}
	if len(scored) > 0 {
		fmt.Fprintln(w, "\n## Search recall\n\nObsidian hits in the compared spaces (up to 200 per query) against obs-srv's top 200.\n\n| query | obsidian | both | recall | obs-srv total |\n|---|---|---|---|---|")
		for _, q := range scored {
			rec := "n/a"
			if q.Recall >= 0 {
				rec = fmt.Sprintf("%.1f%%", 100*q.Recall)
			}
			fmt.Fprintf(w, "| %s | %d | %d | %s | %d |\n", mdEscape(q.Query), q.RecallObsidian, q.RecallBoth, rec, q.SrvTotal)
		}
	}
	if len(over) > 0 {
		fmt.Fprintln(w, "\n## Search recall: queries with more than 200 Obsidian hits\n\nNot scored: obs-srv returns at most 200 hits.\n\n| query | obsidian hits in spaces | obs-srv total |\n|---|---|---|")
		for _, q := range over {
			fmt.Fprintf(w, "| %s | %d | %d |\n", mdEscape(q.Query), q.RecallObsidian, q.SrvTotal)
		}
	}

	writeSearchSyntax(w, res.SearchSyntax)

	if len(res.PropertyTypes) > 0 {
		fmt.Fprintln(w, "\n## Property types\n\nType names differ between the two sides and are not counted as mismatches.\n\n| property | obsidian type | obsidian count | obs-srv types | obs-srv count |\n|---|---|---|---|---|")
		for _, p := range res.PropertyTypes {
			fmt.Fprintf(w, "| %s | %s | %d | %s | %d |\n", mdEscape(p.Name), mdEscape(p.ObsidianType), p.ObsidianCount, mdEscape(strings.Join(p.SrvTypes, ", ")), p.SrvCount)
		}
	}
	if len(res.AliasesUnparsed) > 0 {
		fmt.Fprintf(w, "\n## Unparsed alias lines\n\n%d lines of `aliases verbose` could not be split into alias and path.\n\n", len(res.AliasesUnparsed))
		for i, l := range res.AliasesUnparsed {
			if i >= maxItemsPerCategory {
				fmt.Fprintf(w, "- ... %d more in diff.json\n", len(res.AliasesUnparsed)-i)
				break
			}
			fmt.Fprintf(w, "- `%s`\n", mdEscape(l))
		}
	}
	if rn := res.Rename; rn != nil {
		fmt.Fprintf(w, "\n## Rename check\n\nRequested %d notes; %d notes had at least two backlink sources.\n\n", rn.Requested, rn.Candidates)
		for _, n := range rn.Notes {
			switch {
			case n.Skipped != "":
				fmt.Fprintf(w, "- `%s` skipped: %s\n", mdEscape(n.Old), n.Skipped)
			default:
				fmt.Fprintf(w, "- `%s` -> `%s`, %d source notes\n", mdEscape(n.Old), mdEscape(n.New), len(n.Sources))
			}
		}
		if rn.Aborted != "" {
			fmt.Fprintf(w, "\nAborted: %s\n", mdEscape(rn.Aborted))
		}
	}

	fmt.Fprint(w, "\n## obs-srv lint counts\n\n")
	for _, k := range sortedKeys(res.LintCounts) {
		fmt.Fprintf(w, "- %s: %d\n", k, res.LintCounts[k])
	}

	for _, cat := range orderedCategories() {
		for _, scope := range []string{scopeMain, scopeOther} {
			var items []Item
			for _, it := range res.Items {
				if it.Category == cat && it.Scope == scope {
					items = append(items, it)
				}
			}
			if len(items) == 0 {
				continue
			}
			fmt.Fprintf(w, "\n## Differences: %s (%s)\n\n", cat, scope)
			if len(items) > maxItemsPerCategory {
				fmt.Fprintf(w, "Showing the first %d of %d; the rest is in diff.json.\n\n", maxItemsPerCategory, len(items))
				items = items[:maxItemsPerCategory]
			}
			for _, it := range items {
				fmt.Fprintf(w, "- [%s] `%s`%s\n", it.Class, mdEscape(it.Path), itemTail(it))
				if it.Diff != "" {
					fmt.Fprintf(w, "\n  ```diff\n%s\n  ```\n\n", indent(strings.ReplaceAll(it.Diff, "```", "'''"), "  "))
				}
			}
		}
	}
}

func orderedCategories() []string {
	out := make([]string, len(categoryOrder))
	for c, i := range categoryOrder {
		out[i] = c
	}
	return out
}

func classCounts(s Stats) string {
	var parts []string
	for _, k := range sortedKeys(s.ByClass) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, s.ByClass[k]))
	}
	return strings.Join(parts, ", ")
}

func itemTail(it Item) string {
	var b strings.Builder
	if it.Line > 0 {
		fmt.Fprintf(&b, " line %d", it.Line)
	}
	if it.Raw != "" {
		fmt.Fprintf(&b, " `%s`", mdEscape(it.Raw))
	}
	if it.Obsidian != "" || it.ObsSrv != "" {
		fmt.Fprintf(&b, " obsidian=%s obs-srv=%s", mdEscape(it.Obsidian), mdEscape(it.ObsSrv))
	}
	if len(it.Candidates) > 0 {
		fmt.Fprintf(&b, " candidates=[%s]", mdEscape(strings.Join(it.Candidates, ", ")))
	}
	if len(it.OnlyObsidian) > 0 {
		fmt.Fprintf(&b, " only-obsidian=[%s]", mdEscape(strings.Join(it.OnlyObsidian, ", ")))
	}
	if len(it.OnlyObsSrv) > 0 {
		fmt.Fprintf(&b, " only-obs-srv=[%s]", mdEscape(strings.Join(it.OnlyObsSrv, ", ")))
	}
	if it.Detail != "" {
		fmt.Fprintf(&b, " (%s)", mdEscape(it.Detail))
	}
	return b.String()
}

// writeOutputs writes report.md and diff.json into dir (created if needed).
func writeOutputs(dir string, res *Result) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var md strings.Builder
	writeReport(&md, res)
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(md.String()), 0o600); err != nil {
		return err
	}
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "diff.json"), data, 0o600)
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// writeSearchSyntax lists the search-syntax queries of the main vault: scored
// ones first, then those not scored because Obsidian found more than 200 notes.
func writeSearchSyntax(w io.Writer, qs []SyntaxResult) {
	var scored, over []SyntaxResult
	for _, q := range qs {
		if q.Over200 {
			over = append(over, q)
		} else {
			scored = append(scored, q)
		}
	}
	if len(scored) > 0 {
		fmt.Fprintln(w, "\n## Search syntax\n\nSets of markdown paths for Obsidian search syntax queries: Obsidian against obs-srv mode `obsidian` (limit 200, all spaces). Queries where the sets differ are listed under the search-syntax differences with the first 20 paths of each side.\n\n| query | obsidian | obs-srv | both | result |\n|---|---|---|---|---|")
		for _, q := range scored {
			res := "same"
			switch {
			case q.Error != "":
				res = "error: " + mdEscape(q.Error)
			case !q.Same:
				res = fmt.Sprintf("different (only obsidian %d, only obs-srv %d)", q.ObsidianCount-q.Both, q.SrvCount-q.Both)
			}
			fmt.Fprintf(w, "| %s | %d | %d | %d | %s |\n", mdEscape(q.Query), q.ObsidianCount, q.SrvCount, q.Both, res)
		}
	}
	if len(over) > 0 {
		fmt.Fprintln(w, "\n## Search syntax: queries with more than 200 Obsidian hits\n\nNot scored: obs-srv returns at most 200 hits.\n\n| query | obsidian | obs-srv total | both (in obs-srv's top 200) |\n|---|---|---|---|")
		for _, q := range over {
			fmt.Fprintf(w, "| %s | %d | %d | %d |\n", mdEscape(q.Query), q.ObsidianCount, q.SrvTotal, q.Both)
		}
	}
}
