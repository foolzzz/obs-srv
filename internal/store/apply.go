package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

const maxOps = 100
const maxReasonChars = 200

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// fstate is the in-memory state of one path while a batch is being built.
type fstate struct {
	path       string
	origExists bool
	orig       []byte
	origMode   fs.FileMode
	origSHA    string
	exists     bool
	content    []byte
	touched    bool // an explicit op already did its sha check on this path
	edited     bool // content changed by something other than link rewrites
	gone       bool // removed by rm
	fromMove   bool // created as the target of mv in this batch
	shifts     []shift
}

// shift records that a link rewrite changed the length of the content at and
// after offset at (in snapshot coordinates) by delta bytes.
type shift struct{ at, delta int }

func (st *fstate) changed() bool {
	if st.exists != st.origExists {
		return true
	}
	return st.exists && !bytes.Equal(st.content, st.orig)
}

type batch struct {
	s      *Store
	states map[string]*fstate
	order  []string
	lower  map[string]string
}

func (b *batch) load(rel string) (*fstate, error) {
	if st, ok := b.states[rel]; ok {
		return st, nil
	}
	if other, ok := b.lower[strings.ToLower(rel)]; ok {
		return nil, api.Errorf(api.CodeConflict, "path %q differs only in case from %q in the same batch", rel, other)
	}
	st := &fstate{path: rel, origMode: 0o644}
	fi, err := os.Lstat(b.s.abs(rel))
	switch {
	case err == nil:
		if fi.IsDir() {
			return nil, api.Errorf(api.CodeBadRequest, "%q is a directory", rel)
		}
		data, err := os.ReadFile(b.s.abs(rel))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}
		st.origExists, st.exists = true, true
		st.orig, st.content = data, data
		st.origMode = fi.Mode().Perm()
		st.origSHA = shaHex(data)
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, fmt.Errorf("stat %s: %w", rel, err)
	}
	b.states[rel] = st
	b.order = append(b.order, rel)
	b.lower[strings.ToLower(rel)] = rel
	return st, nil
}

func validate(s *Store, req api.ApplyRequest) (clean []api.Op, err error) {
	if n := len(req.Ops); n < 1 || n > maxOps {
		return nil, api.Errorf(api.CodeBadRequest, "ops must contain 1..%d operations, got %d", maxOps, n)
	}
	reason := req.Reason
	if strings.TrimSpace(reason) == "" {
		return nil, api.Errorf(api.CodeBadRequest, "reason is required")
	}
	if strings.ContainsAny(reason, "\r\n") {
		return nil, api.Errorf(api.CodeBadRequest, "reason must be a single line")
	}
	if utf8.RuneCountInString(reason) > maxReasonChars {
		return nil, api.Errorf(api.CodeBadRequest, "reason is longer than %d characters", maxReasonChars)
	}
	clean = make([]api.Op, len(req.Ops))
	for i, op := range req.Ops {
		wrap := func(err error) error {
			var ae *api.Error
			if errors.As(err, &ae) {
				cp := *ae
				cp.Message = fmt.Sprintf("op %d (%s): %s", i, op.Op, ae.Message)
				return &cp
			}
			return err
		}
		switch op.Op {
		case api.OpWrite, api.OpEdit, api.OpAppend, api.OpPrepend, api.OpMove, api.OpRemove, api.OpPropSet, api.OpPropRemove, api.OpTask:
		default:
			return nil, wrap(api.Errorf(api.CodeBadRequest, "unknown op %q", op.Op))
		}
		p, err := vault.CleanPath(op.Path)
		if err != nil {
			return nil, wrap(err)
		}
		op.Path = p
		writable := func(p string) error {
			if !vault.WritableExt[strings.ToLower(path.Ext(p))] {
				return api.Errorf(api.CodeBadRequest, "extension of %q is not writable", p)
			}
			return nil
		}
		switch op.Op {
		case api.OpWrite:
			if len(op.Content) > s.opts.MaxFileBytes {
				return nil, wrap(api.Errorf(api.CodeBadRequest, "content exceeds %d bytes", s.opts.MaxFileBytes))
			}
			fallthrough
		case api.OpEdit, api.OpAppend, api.OpPrepend:
			if err := writable(p); err != nil {
				return nil, wrap(err)
			}
			if op.Op == api.OpEdit && op.Old == "" {
				return nil, wrap(api.Errorf(api.CodeBadRequest, "edit needs a non-empty old text"))
			}
		case api.OpMove:
			to, err := vault.CleanPath(op.To)
			if err != nil {
				return nil, wrap(err)
			}
			if err := writable(to); err != nil {
				return nil, wrap(err)
			}
			if to == p {
				return nil, wrap(api.Errorf(api.CodeBadRequest, "mv source and target are the same"))
			}
			if err := vault.CheckInside(s.root, to); err != nil {
				return nil, wrap(asAPIOrWrap(err))
			}
			op.To = to
		case api.OpPropSet, api.OpPropRemove, api.OpTask:
			if err := validatePropOp(op); err != nil {
				return nil, wrap(err)
			}
		}
		if err := vault.CheckInside(s.root, p); err != nil {
			return nil, wrap(asAPIOrWrap(err))
		}
		clean[i] = op
	}
	return clean, nil
}

func asAPIOrWrap(err error) error {
	var ae *api.Error
	if errors.As(err, &ae) {
		return err
	}
	if errors.Is(err, syscall.ENOTDIR) {
		return api.Errorf(api.CodeBadRequest, "a parent of the path is a file, not a directory")
	}
	return fmt.Errorf("check path: %w", err)
}

// checkCase rejects a path whose existing counterpart differs only in case
// (volumes may be case-insensitive) and paths whose parent is a file.
func (s *Store) checkCase(rel string) error {
	parts := strings.Split(rel, "/")
	dir := s.root
	prefix := ""
	for i, part := range parts {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("list %s: %w", dir, err)
		}
		var exact, fold fs.DirEntry
		for _, e := range entries {
			switch {
			case e.Name() == part:
				exact = e
			case strings.EqualFold(e.Name(), part) && fold == nil:
				fold = e
			}
		}
		if exact == nil {
			if fold != nil {
				return api.Errorf(api.CodeConflict, "path %q differs only in case from existing %q", rel, prefix+fold.Name())
			}
			return nil
		}
		if i < len(parts)-1 {
			fi, err := os.Stat(filepath.Join(dir, part))
			if err != nil {
				return nil
			}
			if !fi.IsDir() {
				return api.Errorf(api.CodeBadRequest, "%q is a file, not a directory", prefix+part)
			}
		}
		dir = filepath.Join(dir, part)
		prefix += part + "/"
	}
	return nil
}

type opOutcome struct {
	op   string
	path string // final path reported to the caller
}

// Apply validates and applies req as one unit for caller. It returns the new
// commit (if any git-tracked file changed) and per-op results.
func (s *Store) Apply(ctx context.Context, caller string, req api.ApplyRequest) (api.ApplyResponse, error) {
	ops, err := validate(s, req)
	if err != nil {
		return api.ApplyResponse{}, err
	}
	for _, op := range ops {
		for _, p := range []string{op.Path, op.To} {
			if p == "" {
				continue
			}
			if err := s.checkCase(p); err != nil {
				return api.ApplyResponse{}, err
			}
		}
	}

	t0 := time.Now()
	unlock, err := s.lock(ctx)
	if err != nil {
		return api.ApplyResponse{}, err
	}
	defer unlock()
	phases := map[string]time.Duration{"lock_wait": s.phase("lock_wait", t0)}
	defer func() {
		slog.Debug("write phases", "caller", caller, "phases_ms", phasesMS(phases))
	}()

	b := &batch{s: s, states: map[string]*fstate{}, lower: map[string]string{}}
	outcomes := make([]opOutcome, len(ops))
	rewritten := map[string]bool{}
	for i, op := range ops {
		if err := ctx.Err(); err != nil {
			return api.ApplyResponse{}, err
		}
		if err := b.apply(op, rewritten); err != nil {
			var ae *api.Error
			if errors.As(err, &ae) {
				cp := *ae
				cp.Message = fmt.Sprintf("op %d (%s %s): %s", i, op.Op, op.Path, ae.Message)
				return api.ApplyResponse{}, &cp
			}
			return api.ApplyResponse{}, err
		}
		outcomes[i] = opOutcome{op: op.Op, path: op.Path}
		if op.Op == api.OpMove {
			outcomes[i].path = op.To
		}
	}

	var changed []*fstate
	for _, p := range b.order {
		st := b.states[p]
		if !st.changed() {
			continue
		}
		if st.exists && len(st.content) > s.opts.MaxFileBytes {
			return api.ApplyResponse{}, api.Errorf(api.CodeBadRequest, "resulting file %q exceeds %d bytes", p, s.opts.MaxFileBytes)
		}
		changed = append(changed, st)
	}

	// Commit out-of-band edits to every touched tracked path first, so the
	// caller's commit never carries someone else's changes.
	t0 = time.Now()
	// Only paths this store did not itself commit last (or that changed on
	// disk since) can hold out-of-band edits; ask git about those alone.
	var unsure []string
	for _, p := range b.order {
		if s.spaces.Of(p).Git && !s.knownClean(p) {
			unsure = append(unsure, p)
		}
	}
	var extPaths []string
	if len(unsure) > 0 {
		if extPaths, err = s.dirtyTracked(ctx, unsure); err != nil {
			return api.ApplyResponse{}, err
		}
	}
	if len(extPaths) > 0 {
		if _, err := s.commitExternal(ctx, extPaths, "external: out-of-band edit"); err != nil {
			return api.ApplyResponse{}, err
		}
	}
	phases["external_precommit"] = s.phase("external_precommit", t0)

	t0 = time.Now()
	undo, err := s.writeAll(changed)
	if err != nil {
		undo()
		return api.ApplyResponse{}, err
	}
	phases["write_files"] = s.phase("write_files", t0)

	var tracked []string
	for _, st := range changed {
		if s.spaces.Of(st.path).Git {
			tracked = append(tracked, st.path)
		}
	}
	sort.Strings(tracked)
	resp := api.ApplyResponse{}
	if len(tracked) > 0 {
		z := s.spaces.Of(ops[0].Path)
		msg := req.Reason
		if z.CommitPrefix != "" {
			msg = z.CommitPrefix + " " + req.Reason
		}
		msg += "\n\nObs-Srv-Caller: " + caller
		t0 = time.Now()
		commit := s.git.CommitIndexed
		for _, st := range changed {
			if !st.origExists && s.spaces.Of(st.path).Git {
				commit = s.git.Commit // new files need staging first
				break
			}
		}
		h, err := commit(ctx, tracked, caller, msg)
		if err != nil {
			undo()
			return api.ApplyResponse{}, err
		}
		resp.Commit = h
		s.markClean(tracked)
		phases["git_commit"] = s.phase("git_commit", t0)
		if time.Since(s.lastRefresh) >= indexRefreshEvery {
			t0 = time.Now()
			s.refreshIndex(ctx)
			phases["index_refresh"] = s.phase("index_refresh", t0)
		}
	}
	for _, op := range ops {
		for _, p := range []string{op.Path, op.To} {
			if p != "" && !s.spaces.Of(p).Git {
				slog.Info("vault write in untracked space", "caller", caller, "op", op.Op, "path", p)
			}
		}
	}

	for _, o := range outcomes {
		r := api.OpResult{Op: o.op, Path: o.path}
		if o.op != api.OpRemove {
			if st := b.states[o.path]; st != nil && st.exists {
				r.SHA256 = shaHex(st.content)
			}
		}
		resp.Results = append(resp.Results, r)
	}
	for p := range rewritten {
		if st := b.states[p]; st != nil && st.exists {
			resp.Rewritten = append(resp.Rewritten, p)
		}
	}
	sort.Strings(resp.Rewritten)
	return resp, nil
}

func phasesMS(p map[string]time.Duration) map[string]float64 {
	out := make(map[string]float64, len(p))
	for k, d := range p {
		out[k] = float64(d.Microseconds()) / 1000
	}
	return out
}

func conflict(format string, args ...any) error { return api.Errorf(api.CodeConflict, format, args...) }

func (b *batch) apply(op api.Op, rewritten map[string]bool) error {
	switch op.Op {
	case api.OpWrite:
		return b.opWrite(op)
	case api.OpEdit:
		return b.opEdit(op)
	case api.OpAppend:
		return b.opAppend(op)
	case api.OpPrepend:
		return b.opPrepend(op)
	case api.OpMove:
		return b.opMove(op, rewritten)
	case api.OpRemove:
		return b.opRemove(op)
	case api.OpPropSet:
		return b.opPropSet(op)
	case api.OpPropRemove:
		return b.opPropRemove(op)
	case api.OpTask:
		return b.opTask(op)
	}
	return api.Errorf(api.CodeBadRequest, "unknown op %q", op.Op)
}

// checkSHA applies the first-touch hash rules shared by edit, mv and rm.
func checkSHA(st *fstate, want *string) error {
	if st.touched {
		return nil
	}
	if want == nil {
		return conflict("sha256 required")
	}
	if *want != st.origSHA {
		return conflict("sha256 mismatch: the file changed since it was read")
	}
	return nil
}

func (b *batch) opWrite(op api.Op) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.touched && st.origExists {
		switch {
		case op.SHA256 == nil:
			return conflict("sha256 required to overwrite")
		case *op.SHA256 == "":
			return conflict("file already exists")
		case *op.SHA256 != st.origSHA:
			return conflict("sha256 mismatch: the file changed since it was read")
		}
	} else if !st.touched && op.SHA256 != nil && *op.SHA256 != "" {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	st.touched = true
	st.exists, st.gone = true, false
	st.content = []byte(op.Content)
	st.edited = true
	return nil
}

func (b *batch) opEdit(op api.Op) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	if err := checkSHA(st, op.SHA256); err != nil {
		return err
	}
	st.touched = true
	switch n := bytes.Count(st.content, []byte(op.Old)); {
	case n == 0:
		return conflict("old text not found")
	case n > 1:
		return conflict("old text occurs %d times", n)
	}
	st.content = bytes.Replace(st.content, []byte(op.Old), []byte(op.New), 1)
	st.edited = true
	return nil
}

func (b *batch) opAppend(op api.Op) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	st.touched = true
	text := op.Text
	if op.Heading == "" {
		out := append([]byte(nil), st.content...)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		out = append(out, text...)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		st.content = out
	} else {
		res, ok := appendUnderHeading(string(st.content), op.Heading, text)
		if !ok {
			return api.Errorf(api.CodeNotFound, "heading %q not found", op.Heading)
		}
		st.content = []byte(res)
	}
	st.edited = true
	return nil
}

func (b *batch) opPrepend(op api.Op) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	res, ok := prependText(string(st.content), op.Heading, op.Text)
	if !ok {
		return api.Errorf(api.CodeNotFound, "heading %q not found", op.Heading)
	}
	st.touched = true
	st.content = []byte(res)
	st.edited = true
	return nil
}

func (b *batch) opRemove(op api.Op) error {
	st, err := b.load(op.Path)
	if err != nil {
		return err
	}
	if !st.exists {
		return api.Errorf(api.CodeNotFound, "file does not exist")
	}
	if err := checkSHA(st, op.SHA256); err != nil {
		return err
	}
	st.touched = true
	if !op.Force {
		seen := map[string]bool{}
		var srcs []string
		for _, l := range b.s.snapshot().In[op.Path] {
			if l.Source == op.Path || seen[l.Source] {
				continue
			}
			if src := b.states[l.Source]; src != nil && src.gone {
				continue
			}
			seen[l.Source] = true
			srcs = append(srcs, l.Source)
		}
		if len(srcs) > 0 {
			sort.Strings(srcs)
			return &api.Error{Code: api.CodeConflict, Message: fmt.Sprintf("%d note(s) link to this file; use force to delete anyway", len(srcs)), Details: srcs}
		}
	}
	st.exists, st.gone = false, true
	st.content = nil
	return nil
}

// undoFunc restores every file touched so far.
type undoFunc func()

// writeAll writes changed files (new content first, deletions after) and
// returns a function restoring the original state of everything it touched.
func (s *Store) writeAll(changed []*fstate) (undoFunc, error) {
	var done []*fstate
	var createdDirs []string
	undo := func() {
		for i := len(done) - 1; i >= 0; i-- {
			st := done[i]
			if st.origExists {
				_ = atomicWrite(s.abs(st.path), st.orig, st.origMode)
			} else {
				_ = os.Remove(s.abs(st.path))
			}
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
	}
	var writes, removes []*fstate
	for _, st := range changed {
		if st.exists {
			writes = append(writes, st)
		} else {
			removes = append(removes, st)
		}
	}
	for _, st := range writes {
		dir := filepath.Dir(s.abs(st.path))
		created, err := mkdirAllTracked(dir)
		createdDirs = append(createdDirs, created...)
		if err != nil {
			return undo, fmt.Errorf("create directory for %s: %w", st.path, err)
		}
		done = append(done, st)
		if err := atomicWrite(s.abs(st.path), st.content, st.origMode); err != nil {
			return undo, fmt.Errorf("write %s: %w", st.path, err)
		}
	}
	for _, st := range removes {
		done = append(done, st)
		if err := os.Remove(s.abs(st.path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return undo, fmt.Errorf("remove %s: %w", st.path, err)
		}
	}
	return undo, nil
}

// mkdirAllTracked is MkdirAll that reports which directories it created,
// outermost first.
func mkdirAllTracked(dir string) ([]string, error) {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for i, j := 0, len(missing)-1; i < j; i, j = i+1, j-1 {
		missing[i], missing[j] = missing[j], missing[i]
	}
	return missing, nil
}

// atomicWrite writes data to a temp file next to dst and renames it over dst.
func atomicWrite(dst string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".obs-srv-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := syncFile(tmp); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
