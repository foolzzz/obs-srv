package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
)

// maxHistory caps how many commits of an old config history are imported.
const maxHistory = 10000

// ConfigHistory reads the audit trail that earlier versions kept as a git
// repository in the directory of the config file: one commit per admin
// change, author = actor, subject = "<op> <target>", body "source: <addr>".
// It returns the entries oldest first, ready for Import, or none when that
// directory has no repository. The key material in those commits is never
// read: only the commit metadata.
func ConfigHistory(ctx context.Context, configFile string) ([]AuditEntry, error) {
	if real, err := filepath.EvalSymlinks(configFile); err == nil {
		configFile = real
	}
	dir := filepath.Dir(configFile)
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("config history: %w", err)
	}
	g := gitx.New(dir)
	head, err := g.Head(ctx)
	if err != nil {
		return nil, fmt.Errorf("config history: %w", err)
	}
	if head == "" {
		return nil, nil
	}
	out, err := g.Run(ctx, "log", "--reverse", "-n", strconv.Itoa(maxHistory), "--format=%H%x1f%an%x1f%aI%x1f%s%x1f%b%x1e")
	if err != nil {
		return nil, fmt.Errorf("config history: %w", err)
	}
	return parseConfigHistory(out), nil
}

func parseConfigHistory(out string) []AuditEntry {
	var entries []AuditEntry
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
		if op == "" || f[1] == "" {
			continue
		}
		source := "-"
		if s, ok := strings.CutPrefix(strings.TrimSpace(f[4]), "source: "); ok {
			source = strings.TrimSpace(s)
		}
		detail, _ := json.Marshal(map[string]string{"imported_from": "config history", "commit": f[0]})
		entries = append(entries, AuditEntry{Time: t.UTC(), Actor: f[1], Op: op, Target: target, Source: source, Detail: string(detail)})
	}
	return entries
}
