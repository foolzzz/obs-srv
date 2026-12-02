package index

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Obsidian-parity queries. Like the other queries they are policy-free:
// spaces is a membership set (nil = all spaces) and input is validated by the
// service layer, except where noted.

// isMarkdown reports whether the file at p is a markdown note.
func (s *Snapshot) isMarkdown(p string) bool {
	if s.Notes[p] != nil {
		return true
	}
	return strings.EqualFold(path.Ext(p), ".md")
}

// Outline returns the headings of the note at p (exact path).
func (s *Snapshot) Outline(p string) []api.Heading {
	out := []api.Heading{}
	if s == nil {
		return out
	}
	n := s.Notes[p]
	if n == nil {
		return out
	}
	for _, h := range n.Headings {
		out = append(out, api.Heading{Level: h.Level, Text: h.Text, Line: h.Line})
	}
	return out
}

// Aliases lists every frontmatter alias with its note, sorted by lowercase
// alias, then path.
func (s *Snapshot) Aliases(spaces map[string]bool) []api.AliasEntry {
	out := []api.AliasEntry{}
	if s == nil {
		return out
	}
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		for _, a := range n.Aliases {
			if a = strings.TrimSpace(a); a != "" {
				out = append(out, api.AliasEntry{Alias: a, Path: p})
			}
		}
	}
	slices.SortFunc(out, func(a, b api.AliasEntry) int {
		if c := cmp.Compare(strings.ToLower(a.Alias), strings.ToLower(b.Alias)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Alias, b.Alias); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	return out
}

// hasIncomingLink reports whether another file links to p.
func (s *Snapshot) hasIncomingLink(p string) bool {
	for _, l := range s.In[p] {
		if l.Source != p {
			return true
		}
	}
	return false
}

// hasOutgoingLink reports whether note p links to another existing file.
func (s *Snapshot) hasOutgoingLink(p string) bool {
	for _, l := range s.Out[p] {
		switch l.Resolution.Kind {
		case Resolved, ViaAlias:
			if l.Resolution.Path != p {
				return true
			}
		}
	}
	return false
}

// Orphans lists files nothing else links to. Markdown only unless all.
func (s *Snapshot) Orphans(spaces map[string]bool, all bool) []string {
	return s.filterFiles(spaces, all, func(p string) bool { return !s.hasIncomingLink(p) })
}

// Deadends lists markdown notes with no link to another existing file; with
// all, non-markdown files (which never link anywhere) are listed too.
func (s *Snapshot) Deadends(spaces map[string]bool, all bool) []string {
	return s.filterFiles(spaces, all, func(p string) bool {
		return !s.isMarkdown(p) || !s.hasOutgoingLink(p)
	})
}

func (s *Snapshot) filterFiles(spaces map[string]bool, all bool, keep func(p string) bool) []string {
	out := []string{}
	if s == nil {
		return out
	}
	for p, f := range s.Files {
		if f == nil || !inSpaces(f.Space, spaces) {
			continue
		}
		if !all && !s.isMarkdown(p) {
			continue
		}
		if keep(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// folderMatchesPrefix reports whether folder is selected by prefix. A prefix
// ending in "/" selects that folder and everything below it; any other
// prefix is a plain case-insensitive string prefix of the folder path.
func folderMatchesPrefix(folder, prefix string) bool {
	if prefix == "" {
		return true
	}
	lf, lp := strings.ToLower(folder), strings.ToLower(strings.TrimPrefix(prefix, "/"))
	if strings.HasSuffix(lp, "/") {
		dir := strings.TrimSuffix(lp, "/")
		return lf == dir || strings.HasPrefix(lf, lp)
	}
	return strings.HasPrefix(lf, lp)
}

// Folders lists non-hidden folders (not the vault root) that hold files
// directly or in descendants, with counts of files and notes directly inside.
// spaceOf maps a folder path to its space name.
func (s *Snapshot) Folders(prefix string, spaces map[string]bool, spaceOf func(folder string) string) []api.FolderInfo {
	out := []api.FolderInfo{}
	if s == nil {
		return out
	}
	counts := map[string]*api.FolderInfo{}
	touch := func(dir string) *api.FolderInfo {
		fi := counts[dir]
		if fi == nil {
			fi = &api.FolderInfo{Path: dir}
			counts[dir] = fi
		}
		return fi
	}
	for p, f := range s.Files {
		if f == nil || hiddenPath(p) {
			continue
		}
		dir := path.Dir(p)
		if dir == "." {
			continue
		}
		fi := touch(dir)
		fi.Files++
		if s.isMarkdown(p) {
			fi.Notes++
		}
		for up := path.Dir(dir); up != "."; up = path.Dir(up) {
			touch(up)
		}
	}
	for dir, fi := range counts {
		if !folderMatchesPrefix(dir, prefix) || !inSpaces(spaceOf(dir), spaces) {
			continue
		}
		out = append(out, *fi)
	}
	slices.SortFunc(out, func(a, b api.FolderInfo) int { return cmp.Compare(a.Path, b.Path) })
	return out
}

func hiddenPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// propertyType names the Obsidian property type of a decoded YAML value.
func propertyType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "text"
	case bool:
		return "boolean"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return "number"
	case []any:
		return "list"
	case time.Time:
		return "date"
	case map[string]any, map[any]any:
		return "object"
	}
	return "text"
}

// jsonSafe converts YAML-decoded values that encoding/json cannot marshal
// (maps with non-string keys) into ones it can.
func jsonSafe(v any) any {
	switch x := v.(type) {
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[fmt.Sprint(k)] = jsonSafe(e)
		}
		return m
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = jsonSafe(e)
		}
		return m
	case []any:
		l := make([]any, len(x))
		for i, e := range x {
			l[i] = jsonSafe(e)
		}
		return l
	}
	return v
}

// Properties aggregates top-level frontmatter keys across notes. When name is
// set, each note's value of that key is returned as well.
func (s *Snapshot) Properties(spaces map[string]bool, name string) ([]api.PropertyInfo, []api.PropertyValue) {
	infos := []api.PropertyInfo{}
	var values []api.PropertyValue
	if s == nil {
		return infos, nil
	}
	type agg struct {
		count int
		types map[string]bool
	}
	byName := map[string]*agg{}
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		for k, v := range n.Frontmatter {
			if k == "" {
				continue
			}
			a := byName[k]
			if a == nil {
				a = &agg{types: map[string]bool{}}
				byName[k] = a
			}
			a.count++
			a.types[propertyType(v)] = true
			if k == name {
				values = append(values, api.PropertyValue{Path: p, Value: jsonSafe(v)})
			}
		}
	}
	for k, a := range byName {
		types := make([]string, 0, len(a.types))
		for t := range a.types {
			types = append(types, t)
		}
		slices.Sort(types)
		infos = append(infos, api.PropertyInfo{Name: k, Count: a.count, Types: types})
	}
	slices.SortFunc(infos, func(a, b api.PropertyInfo) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(values, func(a, b api.PropertyValue) int { return cmp.Compare(a.Path, b.Path) })
	return infos, values
}

// Tasks lists checkbox tasks. req.Status must be "", "todo" or "done" and
// req.Limit positive (0 = unlimited); the service normalizes both.
func (s *Snapshot) Tasks(req api.TasksRequest, spaces map[string]bool) (api.TasksResponse, error) {
	resp := api.TasksResponse{Tasks: []api.Task{}}
	if req.PathGlob != "" && !doublestar.ValidatePattern(req.PathGlob) {
		return resp, api.Errorf(api.CodeBadRequest, "invalid glob %q", req.PathGlob)
	}
	if s == nil {
		return resp, nil
	}
	paths := make([]string, 0, len(s.Notes))
	for p, n := range s.Notes {
		if n == nil || len(n.Tasks) == 0 || !inSpaces(n.Space, spaces) {
			continue
		}
		if req.PathGlob != "" {
			if ok, _ := doublestar.Match(req.PathGlob, p); !ok {
				continue
			}
		}
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		for _, t := range s.Notes[p].Tasks {
			done := t.Status != " "
			if (req.Status == "todo" && done) || (req.Status == "done" && !done) {
				continue
			}
			resp.Total++
			if req.Limit > 0 && len(resp.Tasks) >= req.Limit {
				resp.Truncated = true
				continue
			}
			resp.Tasks = append(resp.Tasks, api.Task{Path: p, Line: t.Line, Status: t.Status, Done: done, Text: t.Text})
		}
	}
	return resp, nil
}

// suspiciousTagReason explains why tag probably was not meant as a tag, or
// returns "" for a normal tag.
func suspiciousTagReason(tag string) string {
	for _, r := range tag {
		if (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF) {
			return "contains CJK punctuation"
		}
	}
	digits := 0
	for _, r := range tag {
		if r < '0' || r > '9' {
			break
		}
		digits++
	}
	if digits >= 3 {
		return "looks like an issue or PR number"
	}
	return ""
}

// suspiciousTags groups suspicious tags case-insensitively. The first
// spelling in path order is reported.
func (s *Snapshot) suspiciousTags(spaces map[string]bool) []api.SuspiciousTag {
	out := []api.SuspiciousTag{}
	if s == nil {
		return out
	}
	paths := make([]string, 0, len(s.Notes))
	for p, n := range s.Notes {
		if n != nil && inSpaces(n.Space, spaces) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	groups := map[string]*api.SuspiciousTag{}
	for _, p := range paths {
		for _, tag := range s.Notes[p].Tags {
			reason := suspiciousTagReason(tag)
			if reason == "" {
				continue
			}
			key := strings.ToLower(tag)
			g := groups[key]
			if g == nil {
				g = &api.SuspiciousTag{Tag: tag, Reason: reason, Paths: []string{}}
				groups[key] = g
			}
			if !slices.Contains(g.Paths, p) {
				g.Paths = append(g.Paths, p)
			}
		}
	}
	for _, g := range groups {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b api.SuspiciousTag) int { return cmp.Compare(a.Tag, b.Tag) })
	return out
}
