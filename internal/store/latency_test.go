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
	e.st.lastRefresh = time.Now().Add(-time.Hour) // make the periodic refresh due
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

func TestApplyRefreshesStaleIndexWhenDue(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/b.md": "b\n"})
	// Same content, new mtime: what an rsync or a clone leaves behind.
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(e.root, "codex-mem/b.md"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if got := e.gitRun("diff-files", "--name-only"); got != "codex-mem/b.md" {
		t.Fatalf("precondition: stale files = %q", got)
	}
	e.st.lastRefresh = time.Now().Add(-time.Hour) // make the periodic refresh due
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

func TestApplySkipsGitStatusForPathsItCommittedItself(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	var calls func() []string
	e.git.Bin, calls = gitRecorder(t)
	appendOp := api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "more"}

	e.mustApply("alice", "first append", appendOp) // a.md not known clean yet: asks git
	e.mustApply("alice", "second append", appendOp)
	statuses := 0
	for _, c := range calls() {
		if c == "status" {
			statuses++
		}
	}
	if statuses != 1 {
		t.Fatalf("git status calls = %d (calls %v), want 1: the second write must trust its own commit", statuses, calls())
	}

	// An out-of-band edit changes the file stat, so git is consulted again
	// and the edit gets its own commit instead of riding on alice's.
	writeFile(t, e.root, "codex-mem/a.md", "edited elsewhere\n")
	e.mustApply("alice", "third append", appendOp)
	if got := e.gitRun("log", "-2", "--format=%an"); got != "alice\nexternal" {
		t.Fatalf("authors = %q", got)
	}
}

func TestApplyCommitsDeletionsAndNewFiles(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/old.md": "old\n", "codex-mem/keep.md": "keep\n"})
	e.mustApply("alice", "remove old", api.Op{Op: api.OpRemove, Path: "codex-mem/old.md", SHA256: ptr(e.sha("codex-mem/old.md")), Force: true})
	if got := e.gitRun("show", "--name-status", "--format=", "HEAD"); got != "D\tcodex-mem/old.md" {
		t.Fatalf("deletion commit = %q", got)
	}
	e.mustApply("alice", "new and edit",
		api.Op{Op: api.OpWrite, Path: "codex-mem/new.md", SHA256: ptr(""), Content: "n\n"},
		api.Op{Op: api.OpAppend, Path: "codex-mem/keep.md", Text: "more"})
	if got := e.gitRun("show", "--name-status", "--format=", "HEAD"); got != "M\tcodex-mem/keep.md\nA\tcodex-mem/new.md" {
		t.Fatalf("mixed commit = %q", got)
	}
	if got := e.gitRun("status", "--porcelain", "-uall"); got != "" {
		t.Fatalf("work tree not clean: %q", got)
	}
}

// gitRecorder returns a git wrapper script that logs the subcommand of every
// call it forwards to the real git, and a function reading that log.
func gitRecorder(t *testing.T) (script string, calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	script = filepath.Join(dir, "git")
	body := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in status|commit|add|diff|update-index) echo \"$a\" >> '" + logFile + "'; break;; esac; done\n" +
		"exec git \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, func() []string {
		b, _ := os.ReadFile(logFile)
		return strings.Fields(string(b))
	}
}
