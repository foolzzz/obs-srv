package index

import (
	"cmp"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const (
	defaultSearchLimit  = 10
	maxSearchLimit      = 200
	defaultGrepLimit    = 200
	maxGrepLimit        = 2000
	maxGrepContext      = 10
	snippetContextRunes = 80
)

// Query functions operate on a snapshot and are policy-free: the service
// layer validates input, computes the space filter and applies limits'
// defaults before calling them. spaces is a membership set of space names;
// a nil set means "all spaces".

// Search ranks notes by query terms (see the design doc, section "读接口").
func (s *Snapshot) Search(req api.SearchRequest, spaces map[string]bool) api.SearchResponse {
	resp := api.SearchResponse{Hits: []api.SearchHit{}}
	if s == nil {
		return resp
	}
	terms := strings.Fields(strings.ToLower(req.Query))
	if len(terms) == 0 {
		return resp
	}

	reqTags := make([]string, len(req.Tags))
	for i, t := range req.Tags {
		reqTags[i] = strings.ToLower(t)
	}

	type scored struct {
		path         string
		note         *Note
		matchedTerms int
		score        float64
	}

	var candidates []scored
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		if len(reqTags) > 0 && !hasAllTags(n.Tags, reqTags) {
			continue
		}
		if len(req.Where) > 0 && !matchesWhere(n.Frontmatter, req.Where) {
			continue
		}

		notePath := n.Path
		if notePath == "" {
			notePath = p
		}
		lowerPath := strings.ToLower(notePath)
		lowerTitle := strings.ToLower(n.Title)
		lowerSummary := strings.ToLower(frontmatterString(n.Frontmatter, "summary"))
		lowerAliases := lowerSlice(n.Aliases)
		lowerTags := lowerSlice(n.Tags)
		bodyLower := n.Lower
		if bodyLower == "" && n.Content != "" {
			bodyLower = strings.ToLower(n.Content)
		}

		matchedTerms := 0
		var score float64
		for _, term := range terms {
			c5 := strings.Count(lowerPath, term) + strings.Count(lowerTitle, term)
			c3 := countInSlice(lowerAliases, term) + countInSlice(lowerTags, term) + strings.Count(lowerSummary, term)
			c1 := strings.Count(bodyLower, term)
			if c5+c3+c1 > 0 {
				matchedTerms++
				score += float64(c5*5 + c3*3 + c1)
			}
		}
		if matchedTerms == 0 {
			continue
		}
		candidates = append(candidates, scored{
			path:         notePath,
			note:         n,
			matchedTerms: matchedTerms,
			score:        score,
		})
	}

	slices.SortFunc(candidates, func(a, b scored) int {
		if c := cmp.Compare(b.matchedTerms, a.matchedTerms); c != 0 {
			return c
		}
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.path, b.path)
	})

	resp.Total = len(candidates)
	limit := req.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	} else if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	resp.Hits = make([]api.SearchHit, len(candidates))
	for i, c := range candidates {
		f := s.Files[c.path]
		if f == nil {
			f = &c.note.File
		}
		resp.Hits[i] = api.SearchHit{
			NoteMeta:     metaFromFile(c.path, f, c.note),
			Score:        c.score,
			MatchedTerms: c.matchedTerms,
			Snippet:      makeSnippet(noteBody(c.note), "", terms),
		}
	}
	return resp
}

// Grep runs an RE2 pattern line by line over notes.
func (s *Snapshot) Grep(req api.GrepRequest, spaces map[string]bool) (api.GrepResponse, error) {
	pattern := req.Pattern
	if req.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return api.GrepResponse{}, api.Errorf(api.CodeBadRequest, "invalid pattern: %v", err)
	}
	if req.PathGlob != "" && !doublestar.ValidatePattern(req.PathGlob) {
		return api.GrepResponse{}, api.Errorf(api.CodeBadRequest, "invalid path_glob %q", req.PathGlob)
	}

	resp := api.GrepResponse{Matches: []api.GrepMatch{}}
	if s == nil {
		return resp, nil
	}

	ctxLines := req.Context
	if ctxLines < 0 {
		ctxLines = 0
	} else if ctxLines > maxGrepContext {
		ctxLines = maxGrepContext
	}

	limit := req.Limit
	if limit <= 0 {
		limit = defaultGrepLimit
	} else if limit > maxGrepLimit {
		limit = maxGrepLimit
	}

	paths := make([]string, 0, len(s.Notes))
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		notePath := n.Path
		if notePath == "" {
			notePath = p
		}
		if req.PathGlob != "" {
			ok, err := doublestar.Match(req.PathGlob, notePath)
			if err != nil {
				return api.GrepResponse{}, api.Errorf(api.CodeBadRequest, "invalid path_glob %q: %v", req.PathGlob, err)
			}
			if !ok {
				continue
			}
		}
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		pa := s.Notes[a].Path
		if pa == "" {
			pa = a
		}
		pb := s.Notes[b].Path
		if pb == "" {
			pb = b
		}
		return cmp.Compare(pa, pb)
	})

	for _, p := range paths {
		n := s.Notes[p]
		notePath := n.Path
		if notePath == "" {
			notePath = p
		}
		lines := splitLines(n.Content)
		for i, line := range lines {
			if !re.MatchString(line) {
				continue
			}
			if len(resp.Matches) >= limit {
				resp.Truncated = true
				return resp, nil
			}
			var before, after []string
			if ctxLines > 0 {
				if i > 0 {
					start := max(0, i-ctxLines)
					before = slices.Clone(lines[start:i])
				}
				if i+1 < len(lines) {
					end := min(len(lines), i+1+ctxLines)
					after = slices.Clone(lines[i+1 : end])
				}
			}
			resp.Matches = append(resp.Matches, api.GrepMatch{
				Path:   notePath,
				Space:  n.Space,
				Line:   i + 1,
				Text:   line,
				Before: before,
				After:  after,
			})
		}
	}
	return resp, nil
}

// Ls lists files matching a doublestar glob.
func (s *Snapshot) Ls(req api.LsRequest, spaces map[string]bool) (api.LsResponse, error) {
	if req.Glob != "" && !doublestar.ValidatePattern(req.Glob) {
		return api.LsResponse{}, api.Errorf(api.CodeBadRequest, "invalid glob %q", req.Glob)
	}

	resp := api.LsResponse{Entries: []api.NoteMeta{}}
	if s == nil {
		return resp, nil
	}

	paths := make([]string, 0, len(s.Files))
	for p, f := range s.Files {
		if f == nil || !inSpaces(f.Space, spaces) {
			continue
		}
		filePath := f.Path
		if filePath == "" {
			filePath = p
		}
		if req.Glob != "" {
			ok, err := doublestar.Match(req.Glob, filePath)
			if err != nil {
				return api.LsResponse{}, api.Errorf(api.CodeBadRequest, "invalid glob %q: %v", req.Glob, err)
			}
			if !ok {
				continue
			}
		}
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		pa := s.Files[a].Path
		if pa == "" {
			pa = a
		}
		pb := s.Files[b].Path
		if pb == "" {
			pb = b
		}
		return cmp.Compare(pa, pb)
	})

	resp.Entries = make([]api.NoteMeta, 0, len(paths))
	for _, p := range paths {
		f := s.Files[p]
		filePath := f.Path
		if filePath == "" {
			filePath = p
		}
		resp.Entries = append(resp.Entries, metaFromFile(filePath, f, s.Notes[p]))
	}
	return resp, nil
}

// Tags aggregates tags over notes.
func (s *Snapshot) Tags(spaces map[string]bool) api.TagsResponse {
	resp := api.TagsResponse{Tags: []api.TagCount{}}
	if s == nil {
		return resp
	}

	paths := make([]string, 0, len(s.Notes))
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		pa := s.Notes[a].Path
		if pa == "" {
			pa = a
		}
		pb := s.Notes[b].Path
		if pb == "" {
			pb = b
		}
		return cmp.Compare(pa, pb)
	})

	groups := make(map[string]*api.TagCount)
	for _, p := range paths {
		n := s.Notes[p]
		notePath := n.Path
		if notePath == "" {
			notePath = p
		}
		seenInNote := make(map[string]bool, len(n.Tags))
		for _, rawTag := range n.Tags {
			if rawTag == "" {
				continue
			}
			key := strings.ToLower(rawTag)
			if seenInNote[key] {
				continue
			}
			seenInNote[key] = true
			tc, ok := groups[key]
			if !ok {
				tc = &api.TagCount{Tag: rawTag}
				groups[key] = tc
			}
			tc.Count++
			tc.Notes = append(tc.Notes, notePath)
		}
	}

	resp.Tags = make([]api.TagCount, 0, len(groups))
	for _, tc := range groups {
		resp.Tags = append(resp.Tags, *tc)
	}
	slices.SortFunc(resp.Tags, func(a, b api.TagCount) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Tag, b.Tag)
	})
	return resp
}

// LintInput carries space rules the snapshot needs for lint.
type LintInput struct {
	RequiredFields map[string][]string // space name -> required frontmatter fields
	StaleDays      map[string]int      // space name -> stale threshold in days (uses frontmatter imported_at)
	GeneratedSpace string              // space whose first-level directories must be registered
	Registered     []string            // registered directory prefixes in GeneratedSpace
}

// Lint reports unresolved and ambiguous links, missing fields, stale inbox
// items and unregistered generated directories. ExternalCommits is filled by
// the service from git.
func (s *Snapshot) Lint(in LintInput, spaces map[string]bool, now time.Time) api.LintResponse {
	resp := api.LintResponse{
		Unresolved:            []api.Link{},
		Ambiguous:             []api.Link{},
		MissingFields:         []api.MissingFields{},
		StaleInbox:            []api.StaleItem{},
		UnregisteredGenerated: []string{},
		ExternalCommits:       []api.CommitInfo{},
		SuspiciousTags:        []api.SuspiciousTag{},
	}
	if s == nil {
		return resp
	}

	// Unresolved and ambiguous links.
	outSources := make([]string, 0, len(s.Out))
	for src := range s.Out {
		if n := s.Notes[src]; n != nil {
			if !inSpaces(n.Space, spaces) {
				continue
			}
		} else if f := s.Files[src]; f != nil {
			if !inSpaces(f.Space, spaces) {
				continue
			}
		} else if spaces != nil {
			continue
		}
		outSources = append(outSources, src)
	}
	slices.Sort(outSources)

	for _, src := range outSources {
		links := s.Out[src]
		var lines []string
		linesLoaded := false
		for _, l := range links {
			tieBroken := len(l.Resolution.Candidates) > 1
			if l.Resolution.Kind != Unresolved && l.Resolution.Kind != Ambiguous && !tieBroken {
				continue
			}
			if !linesLoaded {
				if n := s.Notes[src]; n != nil {
					lines = splitLines(n.Content)
				}
				linesLoaded = true
			}
			var lineText string
			if l.Line >= 1 && l.Line <= len(lines) {
				lineText = lines[l.Line-1]
			}
			al := ToAPILink(l, lineText)
			if l.Resolution.Kind == Unresolved {
				resp.Unresolved = append(resp.Unresolved, al)
			} else {
				resp.Ambiguous = append(resp.Ambiguous, al)
			}
		}
	}
	linkCmp := func(a, b api.Link) int {
		if c := cmp.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return cmp.Compare(a.Line, b.Line)
	}
	slices.SortStableFunc(resp.Unresolved, linkCmp)
	slices.SortStableFunc(resp.Ambiguous, linkCmp)

	// MissingFields and StaleInbox over notes in sorted path order.
	notePaths := make([]string, 0, len(s.Notes))
	for p, n := range s.Notes {
		if n == nil || !inSpaces(n.Space, spaces) {
			continue
		}
		notePaths = append(notePaths, p)
	}
	slices.SortFunc(notePaths, func(a, b string) int {
		pa := s.Notes[a].Path
		if pa == "" {
			pa = a
		}
		pb := s.Notes[b].Path
		if pb == "" {
			pb = b
		}
		return cmp.Compare(pa, pb)
	})

	for _, p := range notePaths {
		n := s.Notes[p]
		notePath := n.Path
		if notePath == "" {
			notePath = p
		}

		if reqFields := in.RequiredFields[n.Space]; len(reqFields) > 0 {
			var missing []string
			for _, field := range reqFields {
				if isFieldEmpty(n.Frontmatter, field) {
					missing = append(missing, field)
				}
			}
			if len(missing) > 0 {
				resp.MissingFields = append(resp.MissingFields, api.MissingFields{
					Path:   notePath,
					Fields: missing,
				})
			}
		}

		if staleDays := in.StaleDays[n.Space]; staleDays > 0 {
			var raw any
			var hasField bool
			if n.Frontmatter != nil {
				raw, hasField = n.Frontmatter["imported_at"]
			}
			if !hasField || raw == nil {
				resp.StaleInbox = append(resp.StaleInbox, api.StaleItem{
					Path:       notePath,
					ImportedAt: "",
					AgeDays:    -1,
				})
				continue
			}
			importedAt, display, ok := parseImportedAt(raw)
			if !ok {
				resp.StaleInbox = append(resp.StaleInbox, api.StaleItem{
					Path:       notePath,
					ImportedAt: display,
					AgeDays:    -1,
				})
				continue
			}
			ageDays := int(now.Sub(importedAt) / (24 * time.Hour))
			if ageDays > staleDays {
				resp.StaleInbox = append(resp.StaleInbox, api.StaleItem{
					Path:       notePath,
					ImportedAt: display,
					AgeDays:    ageDays,
				})
			}
		}
	}

	resp.SuspiciousTags = s.suspiciousTags(spaces)

	// UnregisteredGenerated over files in GeneratedSpace.
	if in.GeneratedSpace != "" && inSpaces(in.GeneratedSpace, spaces) {
		regPrefixes := make([]string, 0, len(in.Registered))
		for _, r := range in.Registered {
			trimmed := strings.TrimSuffix(r, "/")
			if trimmed == "" {
				continue
			}
			regPrefixes = append(regPrefixes, strings.ToLower(trimmed)+"/")
		}

		filePaths := make([]string, 0, len(s.Files))
		for p, f := range s.Files {
			if f == nil || f.Space != in.GeneratedSpace {
				continue
			}
			filePath := f.Path
			if filePath == "" {
				filePath = p
			}
			filePaths = append(filePaths, filePath)
		}
		slices.Sort(filePaths)

		seenDirs := make(map[string]bool)
		for _, fp := range filePaths {
			parts := strings.Split(fp, "/")
			if len(parts) < 3 {
				continue
			}
			dir := parts[0] + "/" + parts[1] + "/"
			ldir := strings.ToLower(dir)
			if seenDirs[ldir] {
				continue
			}
			covered := false
			for _, rp := range regPrefixes {
				if strings.HasPrefix(ldir, rp) {
					covered = true
					break
				}
			}
			if !covered {
				seenDirs[ldir] = true
				resp.UnregisteredGenerated = append(resp.UnregisteredGenerated, dir)
			}
		}
		slices.Sort(resp.UnregisteredGenerated)
	}

	return resp
}

// Meta converts a file (and its note, if any) to api.NoteMeta.
func (s *Snapshot) Meta(filePath string) (api.NoteMeta, bool) {
	exact, ok := s.lookupPath(filePath)
	if !ok {
		return api.NoteMeta{}, false
	}
	f := s.Files[exact]
	n := s.Notes[exact]
	if f == nil && n == nil {
		return api.NoteMeta{}, false
	}
	if f == nil {
		f = &n.File
	}
	return metaFromFile(exact, f, n), true
}

// ToAPILink converts a resolved link to its wire form.
func ToAPILink(l ResolvedLink, lineText string) api.Link {
	return api.Link{
		Source:     l.Source,
		Line:       l.Line,
		LineText:   lineText,
		Raw:        l.Raw,
		Target:     l.Target,
		Fragment:   l.Fragment,
		Alias:      l.Alias,
		Embed:      l.Embed,
		Resolution: string(l.Resolution.Kind),
		Resolved:   l.Resolution.Path,
		Candidates: slices.Clone(l.Resolution.Candidates),
	}
}

func (s *Snapshot) lookupPath(p string) (string, bool) {
	if s == nil {
		return "", false
	}
	lp := strings.ToLower(p)
	if s.Lower != nil {
		exact, ok := s.Lower[lp]
		return exact, ok
	}
	for k := range s.Files {
		if strings.ToLower(k) == lp {
			return k, true
		}
	}
	for k := range s.Notes {
		if strings.ToLower(k) == lp {
			return k, true
		}
	}
	return "", false
}

func metaFromFile(fallbackPath string, f *File, n *Note) api.NoteMeta {
	p := f.Path
	if p == "" {
		p = fallbackPath
	}
	m := api.NoteMeta{
		Path:    p,
		Space:   f.Space,
		SHA256:  f.SHA256,
		Size:    f.Size,
		ModTime: f.ModTime,
	}
	if n != nil {
		m.IsNote = true
		m.Title = n.Title
		m.Kind = frontmatterString(n.Frontmatter, "kind")
		m.Summary = frontmatterString(n.Frontmatter, "summary")
		if len(n.Tags) > 0 {
			m.Tags = slices.Clone(n.Tags)
		}
		if len(n.Aliases) > 0 {
			m.Aliases = slices.Clone(n.Aliases)
		}
	} else {
		m.Title = path.Base(p)
	}
	return m
}

func inSpaces(z string, spaces map[string]bool) bool {
	return spaces == nil || spaces[z]
}

func frontmatterString(fm map[string]any, key string) string {
	if fm == nil {
		return ""
	}
	v, ok := fm[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func hasAllTags(noteTags, reqTagsLower []string) bool {
	for _, want := range reqTagsLower {
		found := false
		for _, t := range noteTags {
			if strings.ToLower(t) == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func matchesWhere(fm map[string]any, where map[string]string) bool {
	if fm == nil {
		return false
	}
	for k, want := range where {
		val, ok := fm[k]
		if !ok || !matchWhereValue(val, want) {
			return false
		}
	}
	return true
}

func matchWhereValue(val any, want string) bool {
	if val == nil {
		return false
	}
	switch xs := val.(type) {
	case []any:
		for _, item := range xs {
			if item != nil && fmt.Sprint(item) == want {
				return true
			}
		}
		return false
	case []string:
		for _, item := range xs {
			if item == want {
				return true
			}
		}
		return false
	default:
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Slice {
			for i := range rv.Len() {
				elem := rv.Index(i).Interface()
				if elem != nil && fmt.Sprint(elem) == want {
					return true
				}
			}
			return false
		}
		return fmt.Sprint(val) == want
	}
}

func lowerSlice(xs []string) []string {
	if len(xs) == 0 {
		return nil
	}
	out := make([]string, len(xs))
	for i, s := range xs {
		out[i] = strings.ToLower(s)
	}
	return out
}

func countInSlice(xs []string, term string) int {
	total := 0
	for _, s := range xs {
		total += strings.Count(s, term)
	}
	return total
}

func makeSnippet(content, lower string, terms []string) string {
	if content == "" {
		return ""
	}
	if lower == "" {
		lower = strings.ToLower(content)
	}

	// Fast path: when byte lengths match, verify the byte offset directly on
	// content before slicing. Fall back to rune-level mapping whenever lengths
	// differ (e.g. "İ" -> "i") or an equal-length pair of changes shifted offsets.
	if len(lower) == len(content) {
		bestPos := -1
		bestTerm := ""
		for _, term := range terms {
			pos := strings.Index(lower, term)
			if pos >= 0 && (bestPos == -1 || pos < bestPos || (pos == bestPos && len(term) > len(bestTerm))) {
				bestPos = pos
				bestTerm = term
			}
		}
		if bestPos == -1 {
			return headSnippet(content, 2*snippetContextRunes)
		}
		matchEnd := bestPos + len(bestTerm)
		if matchEnd <= len(content) &&
			utf8.RuneStart(content[bestPos]) &&
			(matchEnd == len(content) || utf8.RuneStart(content[matchEnd])) &&
			strings.ToLower(content[bestPos:matchEnd]) == bestTerm {
			startByte := stepBackRunes(content, bestPos, snippetContextRunes)
			endByte := stepForwardRunes(content, matchEnd, snippetContextRunes)
			return flattenSnippet(content[startByte:endByte], startByte > 0, endByte < len(content))
		}
	}

	// Rune-safe fallback: map lowered byte offsets back to exact rune boundaries
	// in the original content.
	var lb strings.Builder
	lb.Grow(len(content))
	runeStarts := make([]int, 0, len(content))
	loByteToRune := make([]int, 0, len(content))
	for byteOff, r := range content {
		rIdx := len(runeStarts)
		runeStarts = append(runeStarts, byteOff)
		lr := strings.ToLower(string(r))
		lb.WriteString(lr)
		for range len(lr) {
			loByteToRune = append(loByteToRune, rIdx)
		}
	}
	totalRunes := len(runeStarts)
	runeStarts = append(runeStarts, len(content))
	lowerStr := lb.String()

	bestPos := -1
	bestLen := 0
	for _, term := range terms {
		pos := strings.Index(lowerStr, term)
		if pos >= 0 && (bestPos == -1 || pos < bestPos || (pos == bestPos && len(term) > bestLen)) {
			bestPos = pos
			bestLen = len(term)
		}
	}
	if bestPos == -1 {
		endRune := min(totalRunes, 2*snippetContextRunes)
		return flattenSnippet(content[:runeStarts[endRune]], false, endRune < totalRunes)
	}

	matchStartRune := loByteToRune[bestPos]
	matchEndRune := loByteToRune[bestPos+bestLen-1] + 1
	startRune := max(0, matchStartRune-snippetContextRunes)
	endRune := min(totalRunes, matchEndRune+snippetContextRunes)
	return flattenSnippet(content[runeStarts[startRune]:runeStarts[endRune]], startRune > 0, endRune < totalRunes)
}

// noteBody is the note text after its frontmatter; snippets never show YAML.
func noteBody(n *Note) string {
	if n.BodyStart > 0 && n.BodyStart <= len(n.Content) {
		return n.Content[n.BodyStart:]
	}
	return n.Content
}

func headSnippet(content string, maxRunes int) string {
	endByte := stepForwardRunes(content, 0, maxRunes)
	return flattenSnippet(content[:endByte], false, endByte < len(content))
}

func stepBackRunes(s string, pos, n int) int {
	for i := 0; i < n && pos > 0; i++ {
		_, size := utf8.DecodeLastRuneInString(s[:pos])
		if size == 0 {
			break
		}
		pos -= size
	}
	return pos
}

func stepForwardRunes(s string, pos, n int) int {
	for i := 0; i < n && pos < len(s); i++ {
		_, size := utf8.DecodeRuneInString(s[pos:])
		if size == 0 {
			break
		}
		pos += size
	}
	return pos
}

func flattenSnippet(s string, cutStart, cutEnd bool) string {
	var b strings.Builder
	b.Grow(len(s) + 6)
	if cutStart {
		b.WriteString("…")
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\r':
			b.WriteByte(' ')
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
		case '\n':
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	if cutEnd {
		b.WriteString("…")
	}
	return b.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func isFieldEmpty(fm map[string]any, field string) bool {
	if fm == nil {
		return true
	}
	v, ok := fm[field]
	if !ok || v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	default:
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Slice {
			return rv.Len() == 0
		}
		return false
	}
}

func parseImportedAt(v any) (time.Time, string, bool) {
	switch x := v.(type) {
	case time.Time:
		if x.IsZero() {
			return time.Time{}, "", false
		}
		if x.Hour() == 0 && x.Minute() == 0 && x.Second() == 0 && x.Nanosecond() == 0 {
			return x, x.Format("2006-01-02"), true
		}
		return x, x.Format(time.RFC3339), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return time.Time{}, "", false
		}
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t, s, true
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t, s, true
		}
		return time.Time{}, s, false
	default:
		return time.Time{}, "", false
	}
}
