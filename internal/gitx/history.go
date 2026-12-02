package gitx

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidCommit is returned when a commit argument does not pass ValidCommit.
var ErrInvalidCommit = errors.New("invalid commit hash")

// ErrUnknownCommit is returned when git cannot resolve a commit hash.
var ErrUnknownCommit = errors.New("unknown commit")

// FileLogEntry is one commit in a file's history returned by FileLog.
type FileLogEntry struct {
	Hash    string
	Author  string
	Email   string // author email; the local part is the key name
	Time    time.Time
	Subject string
	Change  string // A, M, D or R
	Path    string // path the file had in this commit
	OldPath string // previous path when Change == "R"
}

// ValidCommit reports whether s is a 4–40 character hexadecimal commit hash.
// Rejecting everything else before calling git prevents option injection and
// symbolic ref expressions.
func ValidCommit(s string) bool {
	if len(s) < 4 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isHex := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// ResolveCommit validates commit and returns its full 40-character commit hash.
func (g *Git) ResolveCommit(ctx context.Context, commit string) (string, error) {
	if !ValidCommit(commit) {
		return "", fmt.Errorf("%w: %q", ErrInvalidCommit, commit)
	}
	out, err := g.Run(ctx, "rev-parse", commit+"^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		if isUnknownCommitErr(err) {
			return "", fmt.Errorf("%w: %w", ErrUnknownCommit, err)
		}
		return "", err
	}
	return out, nil
}

// FileLog returns commits that touched path, newest first, following renames.
// When limit > 0, at most limit commits are returned.
func (g *Git) FileLog(ctx context.Context, path string, limit int) ([]FileLogEntry, error) {
	head, err := g.Head(ctx)
	if err != nil {
		return nil, err
	}
	if head == "" {
		return nil, nil
	}
	args := []string{"log", "--follow"}
	if limit > 0 {
		args = append(args, "-n", strconv.Itoa(limit))
	}
	args = append(args, "--format=%H%x1f%an%x1f%aI%x1f%s%x1f%ae", "--name-status", "--", path)
	out, err := g.run(ctx, nil, nil, args...)
	if err != nil {
		return nil, err
	}
	return parseFileLog(string(out))
}

func parseFileLog(out string) ([]FileLogEntry, error) {
	var entries []FileLogEntry
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if parts := strings.SplitN(line, "\x1f", 5); len(parts) == 5 && len(parts[0]) == 40 && ValidCommit(parts[0]) {
			t, err := time.Parse(time.RFC3339, parts[2])
			if err != nil {
				return nil, fmt.Errorf("git log: bad date %q: %w", parts[2], err)
			}
			entries = append(entries, FileLogEntry{
				Hash:    parts[0],
				Author:  parts[1],
				Email:   parts[4],
				Time:    t,
				Subject: parts[3],
			})
			continue
		}
		if len(entries) == 0 {
			continue
		}
		cur := &entries[len(entries)-1]
		if cur.Change != "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 || fields[0] == "" {
			continue
		}
		code := fields[0]
		switch {
		case strings.HasPrefix(code, "R") && len(fields) >= 3:
			cur.Change = "R"
			cur.OldPath = fields[1]
			cur.Path = fields[2]
		case strings.HasPrefix(code, "C") && len(fields) >= 3:
			cur.Change = "A"
			cur.Path = fields[2]
		default:
			cur.Change = code[:1]
			cur.Path = fields[1]
		}
	}
	return entries, nil
}

// ShowAt returns the raw file content of path at commit. It returns ok=false
// when the commit exists but path is absent (or not a regular blob) at that commit.
func (g *Git) ShowAt(ctx context.Context, commit, path string) ([]byte, bool, error) {
	if !ValidCommit(commit) {
		return nil, false, fmt.Errorf("%w: %q", ErrInvalidCommit, commit)
	}
	spec := commit + ":" + path
	typ, err := g.Run(ctx, "cat-file", "-t", spec)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, err
		}
		if isUnknownCommitErr(err) {
			return nil, false, fmt.Errorf("%w: %w", ErrUnknownCommit, err)
		}
		if isMissingPathErr(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if typ != "blob" {
		return nil, false, nil
	}
	out, err := g.run(ctx, nil, nil, "show", spec)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, err
		}
		if isUnknownCommitErr(err) {
			return nil, false, fmt.Errorf("%w: %w", ErrUnknownCommit, err)
		}
		if isMissingPathErr(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return out, true, nil
}

// DiffFile returns the unified diff for path between commits from and to.
// When to is empty, from is diffed against the working tree.
func (g *Git) DiffFile(ctx context.Context, from, to, path string) (string, error) {
	if !ValidCommit(from) {
		return "", fmt.Errorf("%w: %q", ErrInvalidCommit, from)
	}
	if to != "" && !ValidCommit(to) {
		return "", fmt.Errorf("%w: %q", ErrInvalidCommit, to)
	}
	args := []string{"diff", "--no-color", from}
	if to != "" {
		args = append(args, to)
	}
	args = append(args, "--", path)
	out, err := g.run(ctx, nil, nil, args...)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		if isUnknownCommitErr(err) {
			return "", fmt.Errorf("%w: %w", ErrUnknownCommit, err)
		}
		return "", err
	}
	return string(out), nil
}

func isUnknownCommitErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown revision") ||
		strings.Contains(msg, "bad revision") ||
		strings.Contains(msg, "invalid object name") ||
		strings.Contains(msg, "not a valid object name") ||
		strings.Contains(msg, "bad object") ||
		strings.Contains(msg, "expected commit type")
}

func isMissingPathErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "does not exist in") ||
		strings.Contains(msg, "exists on disk, but not in") ||
		strings.Contains(msg, "exists, but not in")
}
