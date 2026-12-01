package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Parsers and collectors for the Obsidian CLI commands compared besides the
// metadata-cache export: orphans, deadends, aliases, folders, properties and
// tasks.

// obsAlias is one (alias, path) pair printed by `aliases verbose`.
type obsAlias struct {
	Alias string
	Path  string
}

// obsProp is one entry of `properties format=json`.
type obsProp struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Count int    `json:"count"`
}

// obsTask is one entry of `tasks format=json`.
type obsTask struct {
	Status string
	Text   string
	Path   string
	Line   int // 1-based
}

// obsExtra holds the parsed output of the extra Obsidian commands. A command
// that failed has an entry in Errors and an empty value.
type obsExtra struct {
	Orphans, OrphansAll   []string
	Deadends, DeadendsAll []string
	Aliases               []obsAlias
	AliasesUnparsed       []string
	Folders               []string
	Properties            []obsProp
	Tasks                 []obsTask
	Errors                map[string]string // category -> error
}

// parsePathLines returns the non-empty lines of out, trimmed.
func parsePathLines(out string) []string {
	var paths []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			paths = append(paths, l)
		}
	}
	return paths
}

// parseFolders is parsePathLines without the vault root, which Obsidian
// prints as "/".
func parseFolders(out string) []string {
	var folders []string
	for _, l := range parsePathLines(out) {
		if l = strings.Trim(l, "/"); l != "" {
			folders = append(folders, l)
		}
	}
	return folders
}

func looksLikePath(s string) bool {
	return strings.HasSuffix(strings.ToLower(s), ".md") || strings.Contains(s, "/")
}

// parseAliasesVerbose parses "alias<TAB>path1, path2" lines. An alias may contain
// spaces. A line without a TAB is taken as an alias whose path is printed on a
// later line; when the next TAB-less line looks like a path the two are
// joined. Lines that cannot be placed are returned as unparsed.
func parseAliasesVerbose(out string) (pairs []obsAlias, unparsed []string) {
	pending := ""
	flush := func() {
		if pending != "" {
			unparsed = append(unparsed, pending)
			pending = ""
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if i := strings.LastIndex(line, "\t"); i >= 0 {
			alias, path := strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
			if alias == "" || path == "" {
				flush()
				unparsed = append(unparsed, line)
				continue
			}
			flush()
			// Several notes carrying the same alias share one line:
			// "alias<TAB>path1, path2".
			for _, pp := range strings.Split(path, ", ") {
				if pp = strings.TrimSpace(pp); pp != "" {
					pairs = append(pairs, obsAlias{Alias: alias, Path: pp})
				}
			}
			continue
		}
		line = strings.TrimSpace(line)
		if pending != "" && looksLikePath(line) {
			pairs = append(pairs, obsAlias{Alias: pending, Path: line})
			pending = ""
			continue
		}
		flush()
		pending = line
	}
	flush()
	return pairs, unparsed
}

// parseProperties decodes `properties format=json`.
func parseProperties(out string) ([]obsProp, error) {
	var props []obsProp
	if err := decodeJSONArray(out, &props); err != nil {
		return nil, err
	}
	return props, nil
}

// flexInt decodes a JSON number or a numeric string; Obsidian prints task
// line numbers as strings.
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("not an integer: %q", s)
	}
	*f = flexInt(n)
	return nil
}

// parseTasks decodes `tasks format=json`.
func parseTasks(out string) ([]obsTask, error) {
	var raw []struct {
		Status string  `json:"status"`
		Text   string  `json:"text"`
		File   string  `json:"file"`
		Line   flexInt `json:"line"`
	}
	if err := decodeJSONArray(out, &raw); err != nil {
		return nil, err
	}
	tasks := make([]obsTask, len(raw))
	for i, r := range raw {
		tasks[i] = obsTask{Status: r.Status, Text: r.Text, Path: r.File, Line: int(r.Line)}
	}
	return tasks, nil
}

// decodeJSONArray decodes the JSON array in out, ignoring text around it.
func decodeJSONArray(out string, v any) error {
	i, j := strings.Index(out, "["), strings.LastIndex(out, "]")
	if i < 0 || j < i {
		// An empty result may be printed as nothing at all.
		if strings.TrimSpace(out) == "" {
			return nil
		}
		return fmt.Errorf("no JSON array in output: %.80q", strings.TrimSpace(out))
	}
	if err := json.Unmarshal([]byte(out[i:j+1]), v); err != nil {
		return fmt.Errorf("decode JSON array: %w", err)
	}
	return nil
}

// obsTaskPrefix matches the blockquote, indent, list marker and checkbox in
// front of a task's text.
var obsTaskPrefix = regexp.MustCompile(`^(?:\s*>)*\s*(?:[-*+]|\d+[.)])\s+\[[^\]]?\]`)

// normTaskText strips the markup in front of the task text so that Obsidian's
// whole-line text compares with obs-srv's text after the checkbox.
func normTaskText(s string) string {
	return strings.TrimSpace(obsTaskPrefix.ReplaceAllString(s, ""))
}

// collectObsExtra runs the extra Obsidian commands. A failure in one command
// (including a timeout) is recorded and does not stop the others.
func collectObsExtra(ctx context.Context, r Runner, bin, vault string) *obsExtra {
	x := &obsExtra{Errors: map[string]string{}}
	run := func(cat string, args ...string) (string, bool) {
		out, err := r.Run(ctx, bin, append([]string{"vault=" + vault}, args...)...)
		if err != nil {
			x.Errors[cat] = err.Error()
			return "", false
		}
		return out, true
	}
	if out, ok := run(CatOrphans, "orphans"); ok {
		x.Orphans = parsePathLines(out)
	}
	if out, ok := run(CatOrphansAll, "orphans", "all"); ok {
		x.OrphansAll = parsePathLines(out)
	}
	if out, ok := run(CatDeadends, "deadends"); ok {
		x.Deadends = parsePathLines(out)
	}
	if out, ok := run(CatDeadendsAll, "deadends", "all"); ok {
		x.DeadendsAll = parsePathLines(out)
	}
	if out, ok := run(CatAliases, "aliases", "verbose"); ok {
		x.Aliases, x.AliasesUnparsed = parseAliasesVerbose(out)
	}
	if out, ok := run(CatFolders, "folders"); ok {
		x.Folders = parseFolders(out)
	}
	if out, ok := run(CatPropNames, "properties", "format=json"); ok {
		props, err := parseProperties(out)
		if err != nil {
			x.Errors[CatPropNames] = err.Error()
		}
		x.Properties = props
	}
	if out, ok := run(CatTasks, "tasks", "format=json"); ok {
		tasks, err := parseTasks(out)
		if err != nil {
			x.Errors[CatTasks] = err.Error()
		}
		x.Tasks = tasks
	}
	return x
}
