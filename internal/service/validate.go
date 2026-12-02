package service

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/internal/osearch"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Limits shared by the request validators.
const (
	maxQueryChars   = 500
	maxPatternChars = 1000
	defaultSearch   = 10
	maxSearch       = 200
	maxContext      = 10
	defaultGrep     = 200
	maxGrep         = 2000
	maxReadPaths    = 20
	maxApplyOps     = 1000
)

// normalizeSearch validates a search request and applies defaults.
func normalizeSearch(req api.SearchRequest) (api.SearchRequest, error) {
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		return req, api.Errorf(api.CodeBadRequest, "query must not be empty")
	}
	if utf8.RuneCountInString(req.Query) > maxQueryChars {
		return req, api.Errorf(api.CodeBadRequest, "query longer than %d characters", maxQueryChars)
	}
	switch req.Mode {
	case "", api.SearchKeyword:
		req.Mode = api.SearchKeyword
	case api.SearchObsidian:
		// The query is parsed (and syntax errors reported) by Service.Search.
	default:
		return req, api.Errorf(api.CodeBadRequest, "unknown search mode %q (want %q or %q)", req.Mode, api.SearchKeyword, api.SearchObsidian)
	}
	req.Limit = clamp(req.Limit, defaultSearch, 1, maxSearch)
	return req, nil
}

// SearchLimit is the effective result limit of a search request.
func SearchLimit(n int) int { return clamp(n, defaultSearch, 1, maxSearch) }

// GrepLimit is the effective match limit of a grep request.
func GrepLimit(n int) int { return clamp(n, defaultGrep, 1, maxGrep) }

// parseObsidianQuery parses an Obsidian-syntax query; syntax errors become
// bad_request with the position.
func parseObsidianQuery(query string) (*osearch.Query, error) {
	q, err := osearch.Parse(query)
	if err != nil {
		return nil, api.Errorf(api.CodeBadRequest, "invalid search query: %v", err)
	}
	return q, nil
}

// normalizeGrep validates a grep request, applies defaults and checks that
// the pattern compiles.
func normalizeGrep(req api.GrepRequest) (api.GrepRequest, error) {
	if req.Pattern == "" {
		return req, api.Errorf(api.CodeBadRequest, "pattern must not be empty")
	}
	if utf8.RuneCountInString(req.Pattern) > maxPatternChars {
		return req, api.Errorf(api.CodeBadRequest, "pattern longer than %d characters", maxPatternChars)
	}
	p := req.Pattern
	if req.IgnoreCase {
		p = "(?i)" + p
	}
	if _, err := regexp.Compile(p); err != nil {
		return req, api.Errorf(api.CodeBadRequest, "invalid pattern: %v", err)
	}
	if req.Context < 0 {
		req.Context = 0
	}
	if req.Context > maxContext {
		req.Context = maxContext
	}
	req.Limit = clamp(req.Limit, defaultGrep, 1, maxGrep)
	return req, nil
}

// clamp returns def for v <= 0, otherwise v limited to [lo, hi].
func clamp(v, def, lo, hi int) int {
	if v <= 0 {
		return def
	}
	return max(lo, min(v, hi))
}

// lineRange is a 1-based inclusive range; 0 means open on that side.
type lineRange struct{ from, to int }

// parseLines parses "a-b", "a-" or "-b".
func parseLines(s string) (lineRange, error) {
	bad := func() (lineRange, error) {
		return lineRange{}, api.Errorf(api.CodeBadRequest, "invalid lines %q: want a-b, a- or -b with 1-based line numbers", s)
	}
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok || (a == "" && b == "") {
		return bad()
	}
	var r lineRange
	var err error
	if a != "" {
		if r.from, err = strconv.Atoi(a); err != nil || r.from < 1 {
			return bad()
		}
	}
	if b != "" {
		if r.to, err = strconv.Atoi(b); err != nil || r.to < 1 {
			return bad()
		}
	}
	if r.from != 0 && r.to != 0 && r.to < r.from {
		return bad()
	}
	return r, nil
}

// splitLines splits text into lines keeping their terminators; a trailing
// newline does not produce an extra empty line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// nthLine returns line n (1-based) of text without its terminator, cut to
// at most maxLineText bytes on a rune boundary.
func nthLine(text string, n int) string {
	const maxLineText = 500
	if n < 1 {
		return ""
	}
	for i := 1; i < n; i++ {
		j := strings.IndexByte(text, '\n')
		if j < 0 {
			return ""
		}
		text = text[j+1:]
	}
	if j := strings.IndexByte(text, '\n'); j >= 0 {
		text = text[:j]
	}
	text = strings.TrimSuffix(text, "\r")
	if len(text) > maxLineText {
		cut := maxLineText
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return text
}
