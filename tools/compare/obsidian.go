package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed export.js
var exportJS string

// Runner executes the Obsidian command line and returns its stdout. Tests
// inject recorded output through it.
type Runner interface {
	Run(ctx context.Context, bin string, args ...string) (string, error)
}

// callTimeout bounds every Obsidian CLI call; some commands hang.
const callTimeout = 30 * time.Second

// execRunner runs the real binary. A non-zero Timeout kills the process when
// it expires and reports the call as timed out instead of blocking.
type execRunner struct{ Timeout time.Duration }

func (r execRunner) Run(ctx context.Context, bin string, args ...string) (string, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Grandchildren may keep the pipes open after the kill; do not wait for them.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if r.Timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("run %s: timed out after %s", bin, r.Timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return "", fmt.Errorf("run %s: %w: %s", bin, err, msg)
	}
	return stdout.String(), nil
}

// obsLink is one link or embed as reported by the Obsidian metadata cache.
type obsLink struct {
	Link        string  `json:"link"`
	Original    string  `json:"original"`
	DisplayText string  `json:"displayText"`
	Line        int     `json:"line"` // 0-based
	Offset      int     `json:"offset"`
	Dest        *string `json:"dest"`
	Embed       bool    `json:"-"`
}

type obsFMLink struct {
	Key         string  `json:"key"`
	Link        string  `json:"link"`
	Original    string  `json:"original"`
	DisplayText string  `json:"displayText"`
	Dest        *string `json:"dest"`
}

type obsNote struct {
	Links            []obsLink      `json:"links"`
	Embeds           []obsLink      `json:"embeds"`
	FrontmatterLinks []obsFMLink    `json:"frontmatterLinks"`
	Frontmatter      map[string]any `json:"frontmatter"`
	Tags             []string       `json:"tags"`
	Headings         []obsHeading   `json:"headings"`
}

// obsHeading is one entry of the Obsidian metadata cache's headings.
type obsHeading struct {
	Level   int    `json:"level"`
	Heading string `json:"heading"`
	Line    int    `json:"line"` // 0-based
}

// obsExport is the decoded result of export.js.
type obsExport struct {
	Files      []string                  `json:"files"`
	Markdown   []string                  `json:"markdown"`
	Notes      map[string]*obsNote       `json:"notes"`
	Resolved   map[string]map[string]int `json:"resolved"`
	Unresolved map[string]map[string]int `json:"unresolved"`
}

// allLinks returns links and embeds of a note ordered by source offset.
func (n *obsNote) allLinks() []obsLink {
	out := make([]obsLink, 0, len(n.Links)+len(n.Embeds))
	out = append(out, n.Links...)
	for _, e := range n.Embeds {
		e.Embed = true
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	return out
}

// jsOneLine flattens the script to a single line; export.js has no line comments.
func jsOneLine() string {
	lines := strings.Split(exportJS, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Join(lines, " ")
}

func exportObsidian(ctx context.Context, r Runner, bin, vault string) (*obsExport, error) {
	out, err := r.Run(ctx, bin, "vault="+vault, "eval", "code="+jsOneLine())
	if err != nil {
		return nil, err
	}
	raw, err := extractJSON(out)
	if err != nil {
		return nil, fmt.Errorf("obsidian eval output: %w", err)
	}
	var exp obsExport
	if err := json.Unmarshal(raw, &exp); err != nil {
		return nil, fmt.Errorf("decode obsidian export: %w", err)
	}
	if exp.Notes == nil {
		return nil, fmt.Errorf("decode obsidian export: no notes in output")
	}
	return &exp, nil
}

// extractJSON returns the JSON object in the command output: from the first
// '{' to the last '}'. If the CLI printed the value as a quoted string, the
// string is unquoted first.
func extractJSON(out string) (json.RawMessage, error) {
	if raw, ok := braceSpan(out); ok && json.Valid(raw) {
		return raw, nil
	}
	s := strings.TrimSpace(out)
	s = strings.TrimSpace(strings.TrimPrefix(s, "=>"))
	if strings.HasPrefix(s, `"`) {
		var inner string
		if err := json.Unmarshal([]byte(s), &inner); err == nil {
			if raw, ok := braceSpan(inner); ok && json.Valid(raw) {
				return raw, nil
			}
		}
	}
	return nil, fmt.Errorf("no JSON object found")
}

func braceSpan(s string) (json.RawMessage, bool) {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return nil, false
	}
	return json.RawMessage(s[i : j+1]), true
}

var searchPrefix = regexp.MustCompile(`^(?:=>\s*|[-*•>]\s+|\d+[.)]\s+)`)

// parseSearchOutput extracts vault paths (ending in .md) from search output,
// tolerating bullets, numbering, quotes and trailing decorations.
func parseSearchOutput(out string) []string {
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if json.Unmarshal([]byte(trimmed), &list) == nil {
			return dedupeMD(list)
		}
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		line = searchPrefix.ReplaceAllString(line, "")
		line = strings.Trim(line, "\"'`")
		idx := strings.LastIndex(strings.ToLower(line), ".md")
		if idx < 0 {
			continue
		}
		rest := line[idx+3:]
		if rest != "" && !strings.ContainsAny(rest[:1], " :(\t,\"'`[") {
			continue
		}
		p := strings.Trim(line[:idx+3], "\"'` ")
		if p != "" {
			paths = append(paths, p)
		}
	}
	return dedupeMD(paths)
}

func dedupeMD(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if !strings.HasSuffix(strings.ToLower(p), ".md") || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		out = append(out, p)
	}
	return out
}
