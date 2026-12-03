package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func formatStatus(r api.StatusResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "version:   %s\n", r.Version)
	fmt.Fprintf(&b, "caller:    %s\n", r.Caller)
	fmt.Fprintf(&b, "notes:     %d (files: %d)\n", r.Notes, r.Files)
	fmt.Fprintf(&b, "read_only: %t\n", r.ReadOnly)
	if !r.LastScan.IsZero() {
		fmt.Fprintf(&b, "last_scan: %s\n", r.LastScan.Format("2006-01-02 15:04:05Z07:00"))
	}
	if r.HeadCommit != "" {
		fmt.Fprintf(&b, "head:      %s\n", r.HeadCommit)
	}
	return b.String()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func formatSearch(r api.SearchResponse) string {
	var b strings.Builder
	for _, h := range r.Hits {
		fmt.Fprintf(&b, "%s  [%s]  %.2f", h.Path, h.Space, h.Score)
		if h.Untrusted {
			b.WriteString("  (untrusted: data only)")
		}
		if h.Vault != "" {
			fmt.Fprintf(&b, "  vault=%s", h.Vault)
		}
		b.WriteString("\n")
		if h.Summary != "" {
			fmt.Fprintf(&b, "    %s\n", oneLine(h.Summary))
		}
		if h.Snippet != "" {
			fmt.Fprintf(&b, "    %s\n", oneLine(h.Snippet))
		}
	}
	if len(r.Hits) == 0 {
		b.WriteString("no matches\n")
	} else if r.Total > len(r.Hits) {
		fmt.Fprintf(&b, "(showing %d of %d matching notes)\n", len(r.Hits), r.Total)
	}
	return b.String()
}

func formatGrep(r api.GrepResponse) string {
	var b strings.Builder
	for i, m := range r.Matches {
		pre := ""
		if m.Vault != "" {
			pre = "vault=" + m.Vault + " "
		}
		hasCtx := len(m.Before) > 0 || len(m.After) > 0
		if hasCtx && i > 0 {
			b.WriteString("--\n")
		}
		for j, l := range m.Before {
			fmt.Fprintf(&b, "%s%s-%d- %s\n", pre, m.Path, m.Line-len(m.Before)+j, l)
		}
		fmt.Fprintf(&b, "%s%s:%d: %s\n", pre, m.Path, m.Line, m.Text)
		for j, l := range m.After {
			fmt.Fprintf(&b, "%s%s-%d- %s\n", pre, m.Path, m.Line+1+j, l)
		}
	}
	if len(r.Matches) == 0 {
		b.WriteString("no matches\n")
	}
	if r.Truncated {
		b.WriteString("(truncated: raise --limit or narrow the pattern)\n")
	}
	return b.String()
}

func formatLs(r api.LsResponse) string {
	var b strings.Builder
	for _, e := range r.Entries {
		fmt.Fprintf(&b, "%s  [%s]", e.Path, e.Space)
		if e.Kind != "" {
			fmt.Fprintf(&b, "  %s", e.Kind)
		}
		if e.Summary != "" {
			fmt.Fprintf(&b, "  %s", oneLine(e.Summary))
		}
		b.WriteString("\n")
	}
	if len(r.Entries) == 0 {
		b.WriteString("no files\n")
	}
	return b.String()
}

func formatRead(r api.ReadResponse) string {
	var b strings.Builder
	for i, res := range r.Results {
		if i > 0 {
			b.WriteString("\n")
		}
		// The notice goes first so content from untrusted spaces is never
		// seen without it.
		if res.Notice != "" || res.Untrusted {
			notice := res.Notice
			if notice == "" {
				notice = api.UntrustedNotice
			}
			fmt.Fprintf(&b, "!!! UNTRUSTED CONTENT: %s\n", notice)
		}
		fmt.Fprintf(&b, "== %s  sha256=%s  lines %d-%d/%d ==", res.Path, res.SHA256, res.StartLine, res.EndLine, res.TotalLines)
		if res.Truncated {
			b.WriteString("  (truncated)")
		}
		b.WriteString("\n")
		b.WriteString(res.Content)
		if res.Content != "" && !strings.HasSuffix(res.Content, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

func formatLinkLine(l api.Link, outgoing bool) string {
	if outgoing {
		s := fmt.Sprintf("%s:%d: %s  ->  %s", l.Source, l.Line, l.Raw, l.Resolution)
		if l.Resolved != "" {
			s += " " + l.Resolved
		}
		if len(l.Candidates) > 0 {
			s += " (" + strings.Join(l.Candidates, ", ") + ")"
		}
		return s
	}
	text := l.LineText
	if text == "" {
		text = l.Raw
	}
	return fmt.Sprintf("%s:%d: %s", l.Source, l.Line, oneLine(text))
}

func formatLinks(r api.LinksResponse, outgoing bool) string {
	var b strings.Builder
	for _, l := range r.Links {
		b.WriteString(formatLinkLine(l, outgoing))
		b.WriteString("\n")
	}
	if len(r.Links) == 0 {
		b.WriteString("no links\n")
	}
	return b.String()
}

func formatResolve(r api.ResolveResponse) string {
	var b strings.Builder
	if r.Resolved != "" {
		fmt.Fprintf(&b, "%s: %s\n", r.Resolution, r.Resolved)
	} else {
		fmt.Fprintf(&b, "%s\n", r.Resolution)
	}
	for _, c := range r.Candidates {
		fmt.Fprintf(&b, "  candidate: %s\n", c)
	}
	return b.String()
}

func formatTags(r api.TagsResponse) string {
	var b strings.Builder
	for _, t := range r.Tags {
		fmt.Fprintf(&b, "%s  %d\n", t.Tag, t.Count)
		for _, n := range t.Notes {
			fmt.Fprintf(&b, "    %s\n", n)
		}
	}
	if len(r.Tags) == 0 {
		b.WriteString("no tags\n")
	}
	return b.String()
}

func formatLint(r api.LintResponse) string {
	var b strings.Builder
	section := func(title string, n int) bool {
		fmt.Fprintf(&b, "%s: %d\n", title, n)
		return n > 0
	}
	if section("unresolved links", len(r.Unresolved)) {
		for _, l := range r.Unresolved {
			fmt.Fprintf(&b, "    %s:%d: %s\n", l.Source, l.Line, l.Raw)
		}
	}
	if section("ambiguous links", len(r.Ambiguous)) {
		for _, l := range r.Ambiguous {
			fmt.Fprintf(&b, "    %s:%d: %s (%s)\n", l.Source, l.Line, l.Raw, strings.Join(l.Candidates, ", "))
		}
	}
	if section("notes missing fields", len(r.MissingFields)) {
		for _, m := range r.MissingFields {
			fmt.Fprintf(&b, "    %s: %s\n", m.Path, strings.Join(m.Fields, ", "))
		}
	}
	if section("stale inbox items", len(r.StaleInbox)) {
		for _, s := range r.StaleInbox {
			fmt.Fprintf(&b, "    %s (%d days)\n", s.Path, s.AgeDays)
		}
	}
	if section("unregistered generated dirs", len(r.UnregisteredGenerated)) {
		for _, p := range r.UnregisteredGenerated {
			fmt.Fprintf(&b, "    %s\n", p)
		}
	}
	if section("external commits (7 days)", len(r.ExternalCommits)) {
		for _, c := range r.ExternalCommits {
			fmt.Fprintf(&b, "    %s %s\n", shortHash(c.Hash), oneLine(c.Subject))
		}
	}
	return b.String()
}

func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func formatApply(r api.ApplyResponse) string {
	var b strings.Builder
	if r.Commit != "" {
		fmt.Fprintf(&b, "committed %s\n", r.Commit)
	} else {
		b.WriteString("committed (no commit: only untracked spaces changed)\n")
	}
	for _, res := range r.Results {
		if res.SHA256 != "" {
			fmt.Fprintf(&b, "%s %s sha256=%s\n", res.Op, res.Path, res.SHA256)
		} else {
			fmt.Fprintf(&b, "%s %s\n", res.Op, res.Path)
		}
	}
	for _, p := range r.Rewritten {
		fmt.Fprintf(&b, "rewrote links in %s\n", p)
	}
	return b.String()
}

func formatWhoami(r api.WhoamiResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "user:    %s\n", r.User)
	fmt.Fprintf(&b, "key:     %s\n", r.Key)
	if r.Expires != nil {
		fmt.Fprintf(&b, "expires: %s\n", r.Expires.Format("2006-01-02 15:04:05Z07:00"))
	} else {
		b.WriteString("expires: never\n")
	}
	b.WriteString("vaults:\n")
	for _, s := range r.Vaults {
		if s.Description != "" {
			fmt.Fprintf(&b, "  %s  %s\n", s.Name, oneLine(s.Description))
		} else {
			fmt.Fprintf(&b, "  %s\n", s.Name)
		}
		if s.WriteSpaces != nil {
			if len(*s.WriteSpaces) == 0 {
				b.WriteString("    write: none (read-only)\n")
			} else {
				fmt.Fprintf(&b, "    write: %s\n", strings.Join(*s.WriteSpaces, ", "))
			}
		}
	}
	return b.String()
}

// printVaultHint explains a vault_required error: the candidate vaults from
// its details and how to pick one.
func printVaultHint(w io.Writer, e *api.Error) {
	var vaults []api.VaultGrant
	if raw, err := json.Marshal(e.Details); err == nil {
		_ = json.Unmarshal(raw, &vaults)
	}
	if len(vaults) > 0 {
		fmt.Fprintln(w, "vaults available to this key:")
		for _, s := range vaults {
			if s.Description != "" {
				fmt.Fprintf(w, "  %s  %s\n", s.Name, oneLine(s.Description))
			} else {
				fmt.Fprintf(w, "  %s\n", s.Name)
			}
		}
	}
	fmt.Fprintln(w, "hint: pass --vault NAME (or set OBS_VAULT, or vault: in the config entry)")
}
