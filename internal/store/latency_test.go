package store

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestApplyReportsEveryWritePhase(t *testing.T) {
	var mu sync.Mutex
	got := map[string]int{}
	e := newEnv(t, map[string]string{"codex-mem/seed.md": "seed\n"}, Options{
		Phase: func(phase string, d time.Duration) {
			if d < 0 {
				t.Errorf("negative duration for %s", phase)
			}
			mu.Lock()
			got[phase]++
			mu.Unlock()
		},
	})
	e.mustApply("alice", "add note", api.Op{Op: api.OpWrite, Path: "codex-mem/a.md", SHA256: ptr(""), Content: "a\n"})

	var phases []string
	for p := range got {
		phases = append(phases, p)
	}
	sort.Strings(phases)
	want := "external_precommit,git_commit,index_refresh,lock_wait,write_files"
	if s := strings.Join(phases, ","); s != want {
		t.Fatalf("phases = %s, want %s", s, want)
	}
}

func TestApplyOnlyCommitsExternalEditsOfTouchedPaths(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/b.md": "b\n"})
	writeFile(t, e.root, "codex-mem/a.md", "a edited outside\n")
	writeFile(t, e.root, "codex-mem/b.md", "b edited outside\n")
	writeFile(t, e.root, "codex-mem/c.md", "c untracked\n")

	e.mustApply("alice", "append to a", api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "more"})

	if got := e.gitRun("status", "--porcelain", "-uall"); got != "M codex-mem/b.md\n?? codex-mem/c.md" {
		t.Fatalf("status after apply = %q", got)
	}
	if got := e.gitRun("log", "-2", "--format=%an"); got != "alice\nexternal" {
		t.Fatalf("authors = %q", got)
	}
	if got := e.gitRun("show", "--name-only", "--format=", "HEAD~1"); got != "codex-mem/a.md" {
		t.Fatalf("external commit files = %q", got)
	}
}

func TestApplyLeavesIndexFreshForUntouchedFiles(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/b.md": "b\n"})
	// Same content, new mtime: what an rsync or a clone leaves behind.
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(e.root, "codex-mem/b.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if got := e.gitRun("diff-files", "--name-only"); got != "codex-mem/b.md" {
		t.Fatalf("precondition: stale files = %q", got)
	}
	e.mustApply("alice", "append to a", api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "more"})
	if got := e.gitRun("diff-files", "--name-only"); got != "" {
		t.Fatalf("index still stale after apply: %q", got)
	}
}

func TestInitRefreshesIndexOfExistingRepo(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(e.root, "codex-mem/a.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.gitRun("diff-files", "--name-only"); got != "" {
		t.Fatalf("index stale after Init on an existing repo: %q", got)
	}
}

func TestPendingTracksPathsInQuietPeriod(t *testing.T) {
	const quiet = time.Minute
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	ctx := context.Background()
	if n := e.st.Pending(); n != 0 {
		t.Fatalf("initial pending = %d", n)
	}
	t0 := time.Now()
	old := t0.Add(-time.Hour)
	writeFile(t, e.root, "codex-mem/a.md", "a changed\n")
	if err := os.Chtimes(filepath.Join(e.root, "codex-mem/a.md"), old, old); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name    string
		at      time.Time
		pending int
		commit  bool
	}{
		{"first sighting", t0, 1, false},
		{"still quiet", t0.Add(30 * time.Second), 1, false},
		{"quiet period over", t0.Add(61 * time.Second), 0, true},
		{"nothing left", t0.Add(90 * time.Second), 0, false},
	}
	for _, s := range steps {
		h, _, err := e.st.CommitExternal(ctx, quiet, s.at)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if (h != "") != s.commit || e.st.Pending() != s.pending {
			t.Fatalf("%s: commit=%q pending=%d, want commit=%v pending=%d", s.name, h, e.st.Pending(), s.commit, s.pending)
		}
	}
}
