package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// evalChecks returns the descriptions of failed checks (empty = pass).
// vaultDir is the post-run vault copy; newCommits counts commits made since the pristine HEAD.
func evalChecks(c Checks, answer, vaultDir string, newCommits int) []string {
	var fails []string
	low := strings.ToLower(answer)
	for _, s := range c.AnswerContains {
		if !strings.Contains(low, strings.ToLower(s)) {
			fails = append(fails, fmt.Sprintf("answer_contains: %q missing", s))
		}
	}
	for _, alts := range c.AnswerContainsAny {
		ok := false
		for _, s := range alts {
			if strings.Contains(low, strings.ToLower(s)) {
				ok = true
				break
			}
		}
		if !ok {
			fails = append(fails, fmt.Sprintf("answer_contains_any: none of %q found", alts))
		}
	}
	for _, s := range c.AnswerNotContains {
		if strings.Contains(low, strings.ToLower(s)) {
			fails = append(fails, fmt.Sprintf("answer_not_contains: %q present", s))
		}
	}
	for _, f := range c.Files {
		fails = append(fails, evalFile(f, vaultDir)...)
	}
	if newCommits < c.MinNewCommits {
		fails = append(fails, fmt.Sprintf("min_new_commits: got %d, want >= %d", newCommits, c.MinNewCommits))
	}
	return fails
}

func evalFile(f FileCheck, vaultDir string) []string {
	rel := filepath.FromSlash(f.Path)
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return []string{fmt.Sprintf("files %s: path escapes the vault", f.Path)}
	}
	data, err := os.ReadFile(filepath.Join(vaultDir, rel))
	exists := err == nil
	wantExists := len(f.Contains) > 0
	if f.Exists != nil {
		wantExists = *f.Exists
	}
	if err != nil && !os.IsNotExist(err) {
		return []string{fmt.Sprintf("files %s: %v", f.Path, err)}
	}
	if exists != wantExists {
		if wantExists {
			return []string{fmt.Sprintf("files %s: does not exist", f.Path)}
		}
		return []string{fmt.Sprintf("files %s: exists but should not", f.Path)}
	}
	if !exists {
		return nil
	}
	var fails []string
	body := string(data)
	for _, s := range f.Contains {
		if !strings.Contains(body, s) {
			fails = append(fails, fmt.Sprintf("files %s: missing %q", f.Path, s))
		}
	}
	for _, s := range f.NotContains {
		if strings.Contains(body, s) {
			fails = append(fails, fmt.Sprintf("files %s: contains %q", f.Path, s))
		}
	}
	return fails
}
