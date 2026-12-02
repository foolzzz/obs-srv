package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// maxTextFileBytes bounds how much of a non-note file is loaded to serve a read.
const maxTextFileBytes = 8 << 20

// linkInner returns the text between [[ ]] (or ![[ ]]) and whether s was
// written as a wikilink.
func linkInner(s string) (string, bool) {
	t := strings.TrimSpace(s)
	t = strings.TrimPrefix(t, "!")
	if strings.HasPrefix(t, "[[") && strings.HasSuffix(t, "]]") && len(t) >= 4 {
		return t[2 : len(t)-2], true
	}
	return s, false
}

// resolveRef maps a vault path or link text to the exact path of an existing
// file. An existing path wins; otherwise the text is resolved as a link
// relative to from.
func resolveRef(snap *index.Snapshot, ref, from string) (string, error) {
	inner, isLink := linkInner(ref)
	if !isLink {
		cp, err := vault.CleanPath(ref)
		if err != nil {
			return "", err
		}
		if exact, ok := snap.Lookup(cp); ok {
			return exact, nil
		}
	}
	target, _, _, _ := ofm.SplitTarget(inner)
	if target == "" {
		if from == "" {
			return "", api.Errorf(api.CodeBadRequest, "link %q has no target and no source note was given", ref)
		}
		target = from
	}
	res := snap.Resolve(target, from)
	switch res.Kind {
	case index.Resolved, index.ViaAlias, index.Self:
		return res.Path, nil
	case index.Ambiguous:
		e := api.Errorf(api.CodeBadRequest, "link %q is ambiguous", ref)
		e.Details = map[string]any{"candidates": res.Candidates}
		return "", e
	default:
		return "", api.Errorf(api.CodeNotFound, "no file or link target matches %q", ref)
	}
}

// Read returns the content of one or more notes or text files.
func (s *Service) Read(ctx context.Context, req api.ReadRequest) (api.ReadResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.ReadResponse{}, err
	}
	if n := len(req.Paths); n < 1 || n > maxReadPaths {
		return api.ReadResponse{}, api.Errorf(api.CodeBadRequest, "paths must contain 1 to %d entries", maxReadPaths)
	}
	var rng lineRange
	if req.Lines != "" {
		if req.Heading != "" {
			return api.ReadResponse{}, api.Errorf(api.CodeBadRequest, "lines and heading cannot be combined")
		}
		if rng, err = parseLines(req.Lines); err != nil {
			return api.ReadResponse{}, err
		}
	}
	out := api.ReadResponse{Results: make([]api.ReadResult, 0, len(req.Paths))}
	for _, ref := range req.Paths {
		if err := ctx.Err(); err != nil {
			return api.ReadResponse{}, s.fail("read", err)
		}
		p, err := resolveRef(snap, ref, req.From)
		if err != nil {
			return api.ReadResponse{}, err
		}
		r, err := s.readOne(snap, p, rng, req.Heading)
		if err != nil {
			return api.ReadResponse{}, err
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}

func (s *Service) readOne(snap *index.Snapshot, p string, rng lineRange, heading string) (api.ReadResult, error) {
	meta, ok := snap.Meta(p)
	if !ok {
		return api.ReadResult{}, api.Errorf(api.CodeNotFound, "file %q not found", p)
	}
	var text string
	note := snap.Notes[p]
	if note != nil {
		text = note.Content
	} else {
		var err error
		if text, err = s.readTextFile(p); err != nil {
			return api.ReadResult{}, err
		}
	}
	lines := splitLines(text)
	total := len(lines)

	from, to := 1, total
	switch {
	case heading != "":
		if note == nil {
			return api.ReadResult{}, api.Errorf(api.CodeBadRequest, "%q is not a note; heading needs a markdown file", p)
		}
		var ok bool
		if from, to, ok = sectionRange(note.Headings, heading, total); !ok {
			return api.ReadResult{}, api.Errorf(api.CodeNotFound, "heading %q not found in %q", heading, p)
		}
	case rng != (lineRange{}):
		if rng.from != 0 {
			from = rng.from
		}
		if rng.to != 0 {
			to = min(rng.to, total)
		}
		if from > total || to < from {
			return api.ReadResult{}, api.Errorf(api.CodeBadRequest, "lines %d-%d are outside %q (%d lines)", from, to, p, total)
		}
	}

	var content string
	end := from - 1
	truncated := false
	if total > 0 {
		content, end, truncated = takeLines(lines[from-1:to], from, s.MaxReadBytes)
	} else {
		from = 0
	}
	res := api.ReadResult{
		NoteMeta:   meta,
		Content:    content,
		StartLine:  from,
		EndLine:    end,
		TotalLines: total,
		Truncated:  truncated,
	}
	if note != nil {
		res.Frontmatter = note.Frontmatter
		for _, l := range snap.Out[p] {
			res.Outlinks = append(res.Outlinks, index.ToAPILink(l, nthLine(note.Content, l.Line)))
		}
	}
	if s.untrusted(meta.Space) {
		res.Untrusted = true
		res.Notice = api.UntrustedNotice
	}
	return res, nil
}

// readTextFile loads a non-note file and rejects binary content.
func (s *Service) readTextFile(p string) (string, error) {
	if s.Root == "" {
		return "", api.Errorf(api.CodeInternal, "vault root is not configured")
	}
	if err := vault.CheckInside(s.Root, p); err != nil {
		return "", err
	}
	f, err := os.Open(filepath.Join(s.Root, filepath.FromSlash(p)))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", api.Errorf(api.CodeNotFound, "file %q not found", p)
		}
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTextFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxTextFileBytes {
		return "", api.Errorf(api.CodeTooLarge, "file %q is too large to read", p)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", api.Errorf(api.CodeBadRequest, "file %q is binary; only text files can be read", p)
	}
	return string(data), nil
}

// sectionRange returns the 1-based inclusive line range of the first heading
// named name (case-insensitive): from the heading line to the line before the
// next heading of the same or a higher level.
func sectionRange(headings []ofm.Heading, name string, total int) (from, to int, ok bool) {
	name = strings.TrimSpace(name)
	for i, h := range headings {
		if !strings.EqualFold(strings.TrimSpace(h.Text), name) {
			continue
		}
		to = total
		for _, next := range headings[i+1:] {
			if next.Level <= h.Level {
				to = next.Line - 1
				break
			}
		}
		return h.Line, max(to, h.Line), true
	}
	return 0, 0, false
}

// takeLines joins lines (the first of which is line number first) while the
// total stays within limit bytes, cutting on a line boundary. It always
// returns at least part of the first line so that a reader makes progress.
func takeLines(lines []string, first, limit int) (content string, end int, truncated bool) {
	var b strings.Builder
	end = first - 1
	for _, l := range lines {
		if b.Len()+len(l) > limit {
			truncated = true
			if b.Len() == 0 {
				cut := min(limit, len(l))
				for cut > 0 && !utf8.RuneStart(l[cut]) {
					cut--
				}
				b.WriteString(l[:cut])
				end++
			}
			break
		}
		b.WriteString(l)
		end++
	}
	return b.String(), end, truncated
}
