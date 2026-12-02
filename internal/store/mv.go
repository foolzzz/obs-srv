package store

import (
	"bytes"
	"path"
	"sort"
	"strings"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func errStale() error { return conflict("index is stale, retry") }

// baseKey is how a file is named inside a wikilink: the base name, without
// ".md" for notes and with its extension otherwise.
func baseKey(p string) string {
	b := path.Base(p)
	if strings.EqualFold(path.Ext(b), ".md") {
		return b[:len(b)-3]
	}
	return b
}

// pathKey is the full-path link form (".md" dropped).
func pathKey(p string) string {
	if strings.EqualFold(path.Ext(p), ".md") {
		return p[:len(p)-3]
	}
	return p
}

// baseIsUnique reports whether no file other than newPath would share newPath's
// link name after the move of oldPath.
func (b *batch) baseIsUnique(snap *index.Snapshot, oldPath, newPath string) bool {
	key := baseKey(newPath)
	clash := func(p string) bool {
		if p == oldPath || p == newPath {
			return false
		}
		if st := b.states[p]; st != nil && !st.exists {
			return false
		}
		return strings.EqualFold(baseKey(p), key)
	}
	for p := range snap.Files {
		if clash(p) {
			return false
		}
	}
	for p := range snap.Notes {
		if clash(p) {
			return false
		}
	}
	for p, st := range b.states {
		if st.exists && clash(p) {
			return false
		}
	}
	return true
}

func buildLink(l ofm.Link, target string) string {
	var sb strings.Builder
	if l.Embed {
		sb.WriteByte('!')
	}
	sb.WriteString("[[")
	sb.WriteString(target)
	if l.Fragment != "" {
		sb.WriteString("#" + l.Fragment)
	}
	if l.Alias != "" {
		if l.EscapedPipe {
			sb.WriteString(`\|`)
		} else {
			sb.WriteByte('|')
		}
		sb.WriteString(l.Alias)
	}
	sb.WriteString("]]")
	return sb.String()
}

func (b *batch) opMove(op api.Op, rewritten map[string]bool) error {
	src, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !src.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	if src.fromMove {
		return api.Errorf(api.CodeBadRequest, "file was moved earlier in the same batch; split the batch")
	}
	if err := checkSHA(src, op.SHA256); err != nil {
		return err
	}
	dst, err := b.load(op.To)
	if err != nil {
		return err
	}
	if dst.exists {
		return conflict("target %q already exists", op.To)
	}
	src.touched = true

	snap := b.s.snapshot()
	bySource := map[string][]index.ResolvedLink{}
	for _, l := range snap.In[op.Path] {
		if l.Resolution.Kind != index.Resolved {
			continue
		}
		if b.s.spaces.Of(l.Source).Write == space.WriteDeny {
			continue
		}
		bySource[l.Source] = append(bySource[l.Source], l)
	}
	if len(bySource) > 0 {
		if strings.ContainsAny(op.To, "[]|#") {
			return api.Errorf(api.CodeBadRequest, "target %q contains characters that cannot appear in a link", op.To)
		}
		target := pathKey(op.To)
		if b.baseIsUnique(snap, op.Path, op.To) {
			target = baseKey(op.To)
		}
		sources := make([]string, 0, len(bySource))
		for p := range bySource {
			sources = append(sources, p)
		}
		sort.Strings(sources)
		for _, sp := range sources {
			if err := b.rewriteLinks(snap, sp, bySource[sp], target, op, rewritten); err != nil {
				return err
			}
		}
	}

	dst.exists, dst.gone = true, false
	dst.content = src.content
	dst.touched, dst.fromMove = true, true
	dst.edited, dst.shifts = src.edited, src.shifts
	src.exists, src.content, src.shifts = false, nil, nil
	return nil
}

// rewriteLinks replaces the given links in file sp with links to target.
func (b *batch) rewriteLinks(snap *index.Snapshot, sp string, links []index.ResolvedLink, target string, op api.Op, rewritten map[string]bool) error {
	st, err := b.load(sp)
	if err != nil {
		return err
	}
	if st.gone {
		return nil // deleted earlier in this batch: nothing to keep consistent
	}
	note := snap.Notes[sp]
	if !st.exists || !st.origExists || note == nil || shaHex(st.orig) != note.SHA256 {
		return errStale()
	}
	if st.edited {
		return conflict("%q was edited earlier in this batch; its links cannot be rewritten, split the batch", sp)
	}
	type repl struct {
		start, end int
		text       string
	}
	var repls []repl
	var newShifts []shift
	for _, l := range links {
		ms, me := l.Start, l.End
		for _, sh := range st.shifts {
			if sh.at <= l.Start {
				ms += sh.delta
			}
			if sh.at <= l.End {
				me += sh.delta
			}
		}
		if ms < 0 || me > len(st.content) || ms > me || string(st.content[ms:me]) != l.Raw {
			return errStale()
		}
		text := buildLink(l.Link, target)
		if text == l.Raw {
			continue
		}
		repls = append(repls, repl{ms, me, text})
		newShifts = append(newShifts, shift{at: l.End, delta: len(text) - len(l.Raw)})
	}
	if len(repls) == 0 {
		return nil
	}
	sort.Slice(repls, func(i, j int) bool { return repls[i].start > repls[j].start })
	var out bytes.Buffer
	cur := len(st.content)
	tail := make([][]byte, 0, len(repls)*2+1)
	for _, r := range repls {
		tail = append(tail, st.content[r.end:cur], []byte(r.text))
		cur = r.start
	}
	tail = append(tail, st.content[:cur])
	for i := len(tail) - 1; i >= 0; i-- {
		out.Write(tail[i])
	}
	st.content = out.Bytes()
	st.shifts = append(st.shifts, newShifts...)
	final := sp
	if sp == op.Path {
		final = op.To
	}
	rewritten[final] = true
	return nil
}
