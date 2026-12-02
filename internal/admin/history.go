package admin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// LocalAuthor is the author of changes made by the local admin-key command
// and of snapshots of edits made outside the admin interface.
const LocalAuthor = "local"

// History keeps the config file in a git repository of its own, the directory
// that holds it: one commit per admin change. Only the config file is ever
// staged, by explicit path. Commit messages and the audit listing carry the
// operation, a target name and the source address, never a key or its hash.
type History struct {
	dir  string
	file string
	g    *gitx.Git
}

// NewHistory returns the History of the config file at path.
func NewHistory(configFile string) *History {
	// A symlinked config file: the repository lives next to the real file and
	// commits its content, not the link text.
	if real, err := filepath.EvalSymlinks(configFile); err == nil {
		configFile = real
	}
	dir, file := filepath.Split(configFile)
	if dir == "" {
		dir = "."
	}
	return &History{dir: dir, file: file, g: gitx.New(dir)}
}

// Ensure creates the repository on first use and commits whatever state the
// config file is in (author "local", subject "snapshot"), so the first admin
// change is a reviewable diff and a hand edit is not attributed to an admin.
func (h *History) Ensure(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(h.dir, ".git")); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("config history: %w", err)
		}
		if _, err := h.g.Run(ctx, "init", "-q"); err != nil {
			return fmt.Errorf("config history: %w", err)
		}
		// The history holds key hashes: keep the repository to its owner.
		if err := os.Chmod(filepath.Join(h.dir, ".git"), 0o700); err != nil {
			return fmt.Errorf("config history: %w", err)
		}
	}
	h.excludeLocalFiles()
	if _, err := h.g.Commit(ctx, []string{h.file}, LocalAuthor, "snapshot "+h.file+"\n\nsource: "+LocalAuthor); err != nil {
		return fmt.Errorf("config history: %w", err)
	}
	return nil
}

// excludeLocalFiles keeps what lives next to the config file but is not
// history out of `git status`: the lock file, temp files of config edits and
// the initial admin password (also never staged, since only the config file is
// added by path). Repositories made before the password file existed get the
// line too.
func (h *History) excludeLocalFiles() {
	ex := filepath.Join(h.dir, ".git", "info", "exclude")
	cur, _ := os.ReadFile(ex)
	want := []string{"*.lock", ".config-*.tmp", ".initial-*.tmp", config.InitialPasswordFileName}
	have := map[string]bool{}
	for _, l := range strings.Split(string(cur), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var add string
	for _, w := range want {
		if !have[w] {
			add += w + "\n"
		}
	}
	if add == "" {
		return
	}
	if len(cur) > 0 && !strings.HasSuffix(string(cur), "\n") {
		add = "\n" + add
	}
	if err := os.MkdirAll(filepath.Dir(ex), 0o755); err != nil {
		return
	}
	if f, err := os.OpenFile(ex, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(add)
		f.Close()
	}
}

// Record commits the current config file as one change. op and target must be
// validated names (no spaces or newlines). It returns the commit hash, or ""
// when the file did not change.
func (h *History) Record(ctx context.Context, admin, op, target, source string) (string, error) {
	msg := op + " " + target + "\n\nsource: " + source
	hash, err := h.g.Commit(ctx, []string{h.file}, admin, msg)
	if err != nil {
		return "", fmt.Errorf("config history: %w", err)
	}
	return hash, nil
}

// RecordEvent records something that changed no file, a read of the data (a
// backup or an archive), as an empty commit with the same author, subject and
// source line as a change, so it shows in the audit listing. The caller holds
// the config lock.
func (h *History) RecordEvent(ctx context.Context, admin, op, target, source string) error {
	if err := h.Ensure(ctx); err != nil {
		return err
	}
	if _, err := h.g.CommitEmpty(ctx, admin, op+" "+target+"\n\nsource: "+source); err != nil {
		return fmt.Errorf("config history: %w", err)
	}
	return nil
}

// Log returns the newest limit changes, newest first. A config directory
// without history yields none.
func (h *History) Log(ctx context.Context, limit int) ([]api.AdminAuditEntry, error) {
	if _, err := os.Stat(filepath.Join(h.dir, ".git")); err != nil {
		return nil, nil
	}
	head, err := h.g.Head(ctx)
	if err != nil {
		return nil, fmt.Errorf("config history: %w", err)
	}
	if head == "" {
		return nil, nil
	}
	out, err := h.g.Run(ctx, "log", "-n", strconv.Itoa(limit), "--format=%H%x1f%an%x1f%aI%x1f%s%x1f%b%x1e")
	if err != nil {
		return nil, fmt.Errorf("config history: %w", err)
	}
	var entries []api.AdminAuditEntry
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 5)
		if len(f) != 5 {
			continue
		}
		t, err := time.Parse(time.RFC3339, f[2])
		if err != nil {
			continue
		}
		op, target, _ := strings.Cut(f[3], " ")
		source := "-"
		if s, ok := strings.CutPrefix(strings.TrimSpace(f[4]), "source: "); ok {
			source = strings.TrimSpace(s)
		}
		entries = append(entries, api.AdminAuditEntry{Time: t, Admin: f[1], Op: op, Target: target, Source: source, Commit: f[0]})
	}
	return entries, nil
}
