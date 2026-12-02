package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func wantCode(t *testing.T, err error, code api.ErrorCode) *api.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error, got nil", code)
	}
	if !api.IsCode(err, code) {
		t.Fatalf("expected %s error, got %v", code, err)
	}
	return api.AsError(err)
}

func TestApplyWriteCreatesFileAndCommit(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/seed.md": "seed\n"})
	before := e.head()
	r := e.mustApply("alice", "add tomato note", api.Op{Op: api.OpWrite, Path: "codex-mem/garden/tomato.md", SHA256: ptr(""), Content: "# Tomato\n"})
	if e.read("codex-mem/garden/tomato.md") != "# Tomato\n" {
		t.Fatal("content not written")
	}
	if r.Commit == "" || r.Commit != e.head() || r.Commit == before {
		t.Fatalf("commit = %q head = %q", r.Commit, e.head())
	}
	if len(r.Results) != 1 || r.Results[0].Op != "write" || r.Results[0].Path != "codex-mem/garden/tomato.md" || r.Results[0].SHA256 != shaHex([]byte("# Tomato\n")) {
		t.Fatalf("results = %+v", r.Results)
	}
	got := e.gitRun("log", "-1", "--format=%an|%ae|%cn|%ce|%s|%b")
	if got != "alice|alice@obs-srv.local|alice|alice@obs-srv.local|codex-mem: add tomato note|Obs-Srv-Caller: alice" {
		t.Fatalf("log = %q", got)
	}
	if files := e.gitRun("show", "--name-only", "--format=", "HEAD"); files != "codex-mem/garden/tomato.md" {
		t.Fatalf("commit files = %q", files)
	}
}

func TestApplyWriteShaRules(t *testing.T) {
	const existing = "old\n"
	tests := []struct {
		name string
		path string
		sha  func(e *env) *string
		code api.ErrorCode
	}{
		{"nil sha over existing file", "codex-mem/a.md", func(*env) *string { return nil }, api.CodeConflict},
		{"empty sha over existing file", "codex-mem/a.md", func(*env) *string { return ptr("") }, api.CodeConflict},
		{"wrong sha", "codex-mem/a.md", func(*env) *string { return ptr(strings.Repeat("0", 64)) }, api.CodeConflict},
		{"sha for missing file", "codex-mem/new.md", func(*env) *string { return ptr(strings.Repeat("1", 64)) }, api.CodeNotFound},
		{"matching sha overwrites", "codex-mem/a.md", func(e *env) *string { return ptr(e.sha("codex-mem/a.md")) }, ""},
		{"nil sha creates new file", "codex-mem/new.md", func(*env) *string { return nil }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{"codex-mem/a.md": existing})
			_, err := e.apply("bob", "write", api.Op{Op: api.OpWrite, Path: tt.path, SHA256: tt.sha(e), Content: "new\n"})
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				if e.read(tt.path) != "new\n" {
					t.Fatal("not written")
				}
				return
			}
			wantCode(t, err, tt.code)
			if e.read("codex-mem/a.md") != existing {
				t.Fatal("existing file changed")
			}
		})
	}
}

func TestApplyEdit(t *testing.T) {
	const content = "Water the basil.\nWater the mint.\nPrune the sage once.\n"
	tests := []struct {
		name string
		op   func(e *env) api.Op
		code api.ErrorCode
		msg  string
		want string
	}{
		{"replaces unique text", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "sage once", New: "sage twice"}
		}, "", "", "Water the basil.\nWater the mint.\nPrune the sage twice.\n"},
		{"deletes text with empty new", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "Water the mint.\n"}
		}, "", "", "Water the basil.\nPrune the sage once.\n"},
		{"old text missing", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "rosemary", New: "x"}
		}, api.CodeConflict, "not found", ""},
		{"old text ambiguous", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "Water the", New: "x"}
		}, api.CodeConflict, "occurs 2 times", ""},
		{"empty old text", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "", New: "x"}
		}, api.CodeBadRequest, "", ""},
		{"missing file", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/zzz.md", SHA256: ptr("x"), Old: "a", New: "b"}
		}, api.CodeNotFound, "", ""},
		{"sha mismatch", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", SHA256: ptr("deadbeef"), Old: "basil", New: "x"}
		}, api.CodeConflict, "sha256", ""},
		{"sha absent", func(e *env) api.Op {
			return api.Op{Op: "edit", Path: "codex-mem/a.md", Old: "basil", New: "x"}
		}, api.CodeConflict, "sha256 required", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{"codex-mem/a.md": content})
			head := e.head()
			_, err := e.apply("bob", "edit", tt.op(e))
			if tt.code != "" {
				ae := wantCode(t, err, tt.code)
				if !strings.Contains(ae.Message, tt.msg) {
					t.Fatalf("message %q lacks %q", ae.Message, tt.msg)
				}
				if e.read("codex-mem/a.md") != content || e.head() != head {
					t.Fatal("state changed on failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := e.read("codex-mem/a.md"); got != tt.want {
				t.Fatalf("content = %q", got)
			}
		})
	}
}

func TestApplyAppend(t *testing.T) {
	tests := []struct {
		name    string
		content string
		op      api.Op
		want    string
		code    api.ErrorCode
	}{
		{"at EOF adds missing newline before and after", "line1", api.Op{Text: "line2"}, "line1\nline2\n", ""},
		{"at EOF keeps a single trailing newline", "line1\n", api.Op{Text: "line2\n"}, "line1\nline2\n", ""},
		{"at EOF of empty file", "", api.Op{Text: "first"}, "first\n", ""},
		{"under heading", "## Ideas\n- a\n\n## Done\n", api.Op{Heading: "ideas", Text: "- b"}, "## Ideas\n- a\n- b\n\n## Done\n", ""},
		{"heading only inside code fence", "```\n## Ideas\n```\n", api.Op{Heading: "Ideas", Text: "x"}, "", api.CodeNotFound},
		{"unknown heading", "## Ideas\n", api.Op{Heading: "Nope", Text: "x"}, "", api.CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{"codex-mem/a.md": tt.content})
			op := tt.op
			op.Op, op.Path = api.OpAppend, "codex-mem/a.md"
			_, err := e.apply("bob", "append", op)
			if tt.code != "" {
				wantCode(t, err, tt.code)
				if e.read("codex-mem/a.md") != tt.content {
					t.Fatal("changed on failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := e.read("codex-mem/a.md"); got != tt.want {
				t.Fatalf("content = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyAppendMissingFile(t *testing.T) {
	e := newEnv(t, nil)
	_, err := e.apply("bob", "append", api.Op{Op: api.OpAppend, Path: "codex-mem/none.md", Text: "x"})
	wantCode(t, err, api.CodeNotFound)
}

func TestApplyRemove(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/a.md": "# A\n",
		"codex-mem/b.md": "see [[a]]\n",
		"codex-mem/c.md": "also [[a]] and [[a#x]]\n",
		"codex-mem/d.md": "alone\n",
	})
	e.snap = e.buildSnap()

	t.Run("backlinks block removal and are listed sorted", func(t *testing.T) {
		_, err := e.apply("bob", "rm", api.Op{Op: api.OpRemove, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md"))})
		ae := wantCode(t, err, api.CodeConflict)
		got, _ := ae.Details.([]string)
		if strings.Join(got, ",") != "codex-mem/b.md,codex-mem/c.md" {
			t.Fatalf("details = %v", ae.Details)
		}
		if !e.exists("codex-mem/a.md") {
			t.Fatal("file removed despite conflict")
		}
	})
	t.Run("force removes despite backlinks", func(t *testing.T) {
		r := e.mustApply("bob", "drop a", api.Op{Op: api.OpRemove, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Force: true})
		if e.exists("codex-mem/a.md") || r.Commit == "" || r.Results[0].SHA256 != "" {
			t.Fatalf("exists=%v resp=%+v", e.exists("codex-mem/a.md"), r)
		}
		if _, ok, _ := e.git.ShowHead(context.Background(), "codex-mem/a.md"); ok {
			t.Fatal("deletion not committed")
		}
	})
	t.Run("sha is required and checked", func(t *testing.T) {
		_, err := e.apply("bob", "rm", api.Op{Op: api.OpRemove, Path: "codex-mem/d.md"})
		wantCode(t, err, api.CodeConflict)
		_, err = e.apply("bob", "rm", api.Op{Op: api.OpRemove, Path: "codex-mem/d.md", SHA256: ptr("bad")})
		wantCode(t, err, api.CodeConflict)
		_, err = e.apply("bob", "rm", api.Op{Op: api.OpRemove, Path: "codex-mem/nope.md", SHA256: ptr("bad")})
		wantCode(t, err, api.CodeNotFound)
	})
	t.Run("unlinked file is removed and a self link does not block", func(t *testing.T) {
		e.mustApply("bob", "rm d", api.Op{Op: api.OpRemove, Path: "codex-mem/d.md", SHA256: ptr(e.sha("codex-mem/d.md"))})
		if e.exists("codex-mem/d.md") {
			t.Fatal("not removed")
		}
	})
}

func TestApplyRemoveBacklinkRemovedInSameBatch(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "# A\n", "codex-mem/b.md": "[[a]]\n"})
	e.snap = e.buildSnap()
	e.mustApply("bob", "cleanup",
		api.Op{Op: api.OpRemove, Path: "codex-mem/b.md", SHA256: ptr(e.sha("codex-mem/b.md"))},
		api.Op{Op: api.OpRemove, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md"))})
	if e.exists("codex-mem/a.md") || e.exists("codex-mem/b.md") {
		t.Fatal("files remain")
	}
}

func TestApplyValidation(t *testing.T) {
	long := strings.Repeat("x", 201)
	many := make([]api.Op, 101)
	for i := range many {
		many[i] = api.Op{Op: api.OpWrite, Path: "codex-mem/n.md", SHA256: ptr(""), Content: "x"}
	}
	w := func(p string) api.Op { return api.Op{Op: api.OpWrite, Path: p, SHA256: ptr(""), Content: "x"} }
	tests := []struct {
		name   string
		reason string
		ops    []api.Op
		code   api.ErrorCode
	}{
		{"no ops", "r", nil, api.CodeBadRequest},
		{"too many ops", "r", many, api.CodeBadRequest},
		{"empty reason", "", []api.Op{w("codex-mem/a.md")}, api.CodeBadRequest},
		{"blank reason", "   ", []api.Op{w("codex-mem/a.md")}, api.CodeBadRequest},
		{"multi-line reason", "a\nb", []api.Op{w("codex-mem/a.md")}, api.CodeBadRequest},
		{"long reason", long, []api.Op{w("codex-mem/a.md")}, api.CodeBadRequest},
		{"unknown op", "r", []api.Op{{Op: "chmod", Path: "codex-mem/a.md"}}, api.CodeBadRequest},
		{"parent traversal", "r", []api.Op{w("codex-mem/../../x.md")}, api.CodeBadRequest},
		{"absolute path", "r", []api.Op{w("/etc/x.md")}, api.CodeBadRequest},
		{"hidden path", "r", []api.Op{w(".obsidian/x.md")}, api.CodeForbidden},
		{"git dir", "r", []api.Op{w(".git/x.md")}, api.CodeForbidden},
		{"binary extension", "r", []api.Op{w("codex-mem/x.png")}, api.CodeBadRequest},
		{"no extension", "r", []api.Op{w("codex-mem/x")}, api.CodeBadRequest},
		{"mv to binary extension", "r", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/a.png", SHA256: ptr("x")}}, api.CodeBadRequest},
		{"mv to hidden", "r", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: ".git/a.md", SHA256: ptr("x")}}, api.CodeForbidden},
		{"mv onto itself", "r", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/a.md", SHA256: ptr("x")}}, api.CodeBadRequest},
		{"oversized content", "r", []api.Op{{Op: api.OpWrite, Path: "codex-mem/big.md", SHA256: ptr(""), Content: strings.Repeat("a", 101)}}, api.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"}, Options{MaxFileBytes: 100})
			head := e.head()
			_, err := e.st.Apply(context.Background(), "bob", api.ApplyRequest{Ops: tt.ops, Reason: tt.reason})
			wantCode(t, err, tt.code)
			if e.head() != head {
				t.Fatal("history changed")
			}
		})
	}
}

func TestApplyAcceptsNonNoteSourceForRemoveAndMove(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/pic.png": "not really a png"})
	e.mustApply("bob", "move image", api.Op{Op: api.OpMove, Path: "codex-mem/pic.png", To: "codex-mem/img.base", SHA256: ptr(e.sha("codex-mem/pic.png"))})
	if !e.exists("codex-mem/img.base") || e.exists("codex-mem/pic.png") {
		t.Fatal("move failed")
	}
	e.mustApply("bob", "rm", api.Op{Op: api.OpRemove, Path: "codex-mem/img.base", SHA256: ptr(e.sha("codex-mem/img.base"))})
}

func TestApplyResultingFileTooLarge(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": strings.Repeat("a", 60) + "\n"}, Options{MaxFileBytes: 100})
	_, err := e.apply("bob", "grow", api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: strings.Repeat("b", 60)})
	wantCode(t, err, api.CodeBadRequest)
	if len(e.read("codex-mem/a.md")) != 61 {
		t.Fatal("file changed")
	}
}

func TestApplyRejectsCaseClash(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/Garden/Tomato.md": "t\n", "codex-mem/a.md": "a\n"})
	tests := []struct {
		name string
		op   api.Op
		want string
	}{
		{"file differs in case", api.Op{Op: api.OpWrite, Path: "codex-mem/Garden/tomato.md", SHA256: ptr(""), Content: "x"}, "codex-mem/Garden/Tomato.md"},
		{"directory differs in case", api.Op{Op: api.OpWrite, Path: "codex-mem/garden/new.md", SHA256: ptr(""), Content: "x"}, "codex-mem/Garden"},
		{"mv target differs in case", api.Op{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/A.md", SHA256: ptr("x")}, "codex-mem/a.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.apply("bob", "clash", tt.op)
			ae := wantCode(t, err, api.CodeConflict)
			if !strings.Contains(ae.Message, tt.want) {
				t.Fatalf("message %q lacks %q", ae.Message, tt.want)
			}
		})
	}
}

func TestApplyRejectsFileAsParentDirectory(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	_, err := e.apply("bob", "w", api.Op{Op: api.OpWrite, Path: "codex-mem/a.md/b.md", SHA256: ptr(""), Content: "x"})
	wantCode(t, err, api.CodeBadRequest)
}

func TestApplyBatchIsAtomic(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	head := e.head()
	_, err := e.apply("bob", "batch",
		api.Op{Op: api.OpWrite, Path: "codex-mem/new/n.md", SHA256: ptr(""), Content: "n\n"},
		api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "a", New: "A"},
		api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", Old: "missing", New: "x"},
	)
	ae := wantCode(t, err, api.CodeConflict)
	if !strings.Contains(ae.Message, "op 2") {
		t.Fatalf("message %q should name the failing op", ae.Message)
	}
	if e.read("codex-mem/a.md") != "a\n" || e.exists("codex-mem/new/n.md") || e.exists("codex-mem/new") {
		t.Fatal("working tree changed")
	}
	if e.head() != head || e.gitRun("status", "--porcelain") != "" {
		t.Fatalf("history or status changed: %q", e.gitRun("status", "--porcelain"))
	}
}

func TestApplyLaterOpSeesEarlierResult(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "one\n"})
	r := e.mustApply("bob", "chain",
		api.Op{Op: api.OpWrite, Path: "codex-mem/n.md", SHA256: ptr(""), Content: "x y\n"},
		api.Op{Op: api.OpEdit, Path: "codex-mem/n.md", Old: "y", New: "z"},
		api.Op{Op: api.OpAppend, Path: "codex-mem/n.md", Text: "tail"},
		api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "one", New: "two"},
		api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", Old: "two", New: "three"},
	)
	if e.read("codex-mem/n.md") != "x z\ntail\n" || e.read("codex-mem/a.md") != "three\n" {
		t.Fatalf("n=%q a=%q", e.read("codex-mem/n.md"), e.read("codex-mem/a.md"))
	}
	if len(r.Results) != 5 || r.Results[1].SHA256 != e.sha("codex-mem/n.md") {
		t.Fatalf("results = %+v", r.Results)
	}
	if got := e.gitRun("show", "--name-only", "--format=", "HEAD"); got != "codex-mem/a.md\ncodex-mem/n.md" {
		t.Fatalf("files = %q", got)
	}
}

func TestApplyConcurrentSameShaOnlyOneWins(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "start\n"})
	sha := e.sha("codex-mem/a.md")
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.apply("w", "race", api.Op{Op: api.OpWrite, Path: "codex-mem/a.md", SHA256: ptr(sha), Content: strings.Repeat("v", i+1)})
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case api.IsCode(err, api.CodeConflict):
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d writers succeeded, want 1", ok)
	}
	if e.gitRun("status", "--porcelain") != "" {
		t.Fatal("tree dirty after concurrent writes")
	}
}

func TestApplyDoesNotSweepUnrelatedDirtyFiles(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/b.md": "b\n"})
	writeFile(t, e.root, "codex-mem/b.md", "b edited elsewhere\n")
	writeFile(t, e.root, "codex-mem/untracked.md", "u\n")
	e.gitRun("add", "codex-mem/untracked.md")
	before := e.head()
	e.mustApply("bob", "touch a", api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "a", New: "A"})
	if got := e.gitRun("show", "--name-only", "--format=", "HEAD"); got != "codex-mem/a.md" {
		t.Fatalf("commit files = %q", got)
	}
	if e.gitRun("rev-parse", "HEAD~1") != before {
		t.Fatal("extra commits were created")
	}
	st := e.gitRun("status", "--porcelain")
	if !strings.Contains(st, "M codex-mem/b.md") || !strings.Contains(st, "A  codex-mem/untracked.md") {
		t.Fatalf("status = %q", st)
	}
}

func TestApplyCommitsDirtyTouchedFileAsExternalFirst(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "v1\n"}, Options{ExternalAuthor: "sidecar"})
	writeFile(t, e.root, "codex-mem/a.md", "v1 edited by hand\n")
	e.mustApply("bob", "append", api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "more"})
	log := e.gitRun("log", "-3", "--format=%an|%s")
	lines := strings.Split(log, "\n")
	if lines[0] != "bob|codex-mem: append" || lines[1] != "sidecar|external: out-of-band edit" {
		t.Fatalf("log = %q", log)
	}
	if body := e.gitRun("log", "-2", "--format=%b", "--skip=1"); !strings.Contains(body, "- codex-mem/a.md") {
		t.Fatalf("external body = %q", body)
	}
	if got := e.gitRun("show", "HEAD~1:codex-mem/a.md"); got != "v1 edited by hand" {
		t.Fatalf("external commit content = %q", got)
	}
	if e.read("codex-mem/a.md") != "v1 edited by hand\nmore\n" {
		t.Fatalf("content = %q", e.read("codex-mem/a.md"))
	}
}

func TestApplyFailedBatchLeavesDirtyFilesUncommitted(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "v1\n"})
	writeFile(t, e.root, "codex-mem/a.md", "v1 edited\n")
	head := e.head()
	_, err := e.apply("bob", "bad", api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "zzz", New: "y"})
	wantCode(t, err, api.CodeConflict)
	if e.head() != head {
		t.Fatal("history changed by failed batch")
	}
}

func TestApplyUntrackedSpaceWritesWithoutCommit(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	head := e.head()
	r := e.mustApply("bob", "import", api.Op{Op: api.OpWrite, Path: "inbox/clip.md", SHA256: ptr(""), Content: "clip\n"})
	if r.Commit != "" || e.head() != head || e.read("inbox/clip.md") != "clip\n" {
		t.Fatalf("commit=%q head changed=%v", r.Commit, e.head() != head)
	}
	if e.gitRun("status", "--porcelain") != "" {
		t.Fatal("inbox file should be git-ignored")
	}
}

func TestApplyMixedSpacesCommitsOnlyTrackedPaths(t *testing.T) {
	e := newEnv(t, nil)
	r := e.mustApply("bob", "mixed",
		api.Op{Op: api.OpWrite, Path: "inbox/x.md", SHA256: ptr(""), Content: "x\n"},
		api.Op{Op: api.OpWrite, Path: "codex-mem/y.md", SHA256: ptr(""), Content: "y\n"})
	if r.Commit == "" {
		t.Fatal("no commit")
	}
	if got := e.gitRun("show", "--name-only", "--format=%s", "HEAD"); got != "inbox: mixed\n\ncodex-mem/y.md" {
		t.Fatalf("commit = %q", got)
	}
}

func TestApplyCommitPrefixUsesFirstOpSpace(t *testing.T) {
	e := newEnv(t, nil)
	e.mustApply("bob", "root note", api.Op{Op: api.OpWrite, Path: "Home.md", SHA256: ptr(""), Content: "h\n"})
	if got := e.gitRun("log", "-1", "--format=%s"); got != "vault: root note" {
		t.Fatalf("subject = %q", got)
	}
}

func TestApplyChineseFileNames(t *testing.T) {
	e := newEnv(t, nil)
	e.mustApply("小明", "新增笔记", api.Op{Op: api.OpWrite, Path: "codex-mem/花园/番茄 种植.md", SHA256: ptr(""), Content: "# 番茄\n"})
	e.mustApply("小明", "追加", api.Op{Op: api.OpAppend, Path: "codex-mem/花园/番茄 种植.md", Text: "浇水"})
	if e.read("codex-mem/花园/番茄 种植.md") != "# 番茄\n浇水\n" {
		t.Fatal("content wrong")
	}
	if got := e.gitRun("show", "--name-only", "--format=%an|%s", "HEAD"); got != "小明|codex-mem: 追加\n\ncodex-mem/花园/番茄 种植.md" {
		t.Fatalf("commit = %q", got)
	}
	e.mustApply("小明", "改名", api.Op{Op: api.OpMove, Path: "codex-mem/花园/番茄 种植.md", To: "codex-mem/花园/西红柿.md", SHA256: ptr(e.sha("codex-mem/花园/番茄 种植.md"))})
	if !e.exists("codex-mem/花园/西红柿.md") {
		t.Fatal("move failed")
	}
	if e.gitRun("status", "--porcelain") != "" {
		t.Fatal("tree dirty")
	}
}

func TestApplyCommitFailureRestoresFiles(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n"})
	head := e.head()
	// A stale index lock makes git add/commit fail after the files were written.
	lock := filepath.Join(e.root, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := e.apply("bob", "fail",
		api.Op{Op: api.OpEdit, Path: "codex-mem/a.md", SHA256: ptr(e.sha("codex-mem/a.md")), Old: "a", New: "b"},
		api.Op{Op: api.OpWrite, Path: "codex-mem/sub/new.md", SHA256: ptr(""), Content: "n\n"})
	if err == nil {
		t.Fatal("expected error")
	}
	_ = os.Remove(lock)
	if e.read("codex-mem/a.md") != "a\n" || e.exists("codex-mem/sub/new.md") || e.exists("codex-mem/sub") {
		t.Fatal("files not restored")
	}
	if e.head() != head || e.gitRun("status", "--porcelain") != "" {
		t.Fatalf("git state changed: %q", e.gitRun("status", "--porcelain"))
	}
}

func TestApplyPreservesBytesAndMode(t *testing.T) {
	e := newEnv(t, nil)
	content := "---\r\ntags: [a]\r\n---\r\nbody without newline"
	e.mustApply("bob", "w", api.Op{Op: api.OpWrite, Path: "codex-mem/crlf.md", SHA256: ptr(""), Content: content})
	if e.read("codex-mem/crlf.md") != content {
		t.Fatal("bytes changed")
	}
	p := filepath.Join(e.root, "codex-mem/crlf.md")
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	e.mustApply("bob", "e", api.Op{Op: api.OpEdit, Path: "codex-mem/crlf.md", SHA256: ptr(e.sha("codex-mem/crlf.md")), Old: "tags: [a]", New: "tags: [b]"})
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
	ents, _ := os.ReadDir(filepath.Join(e.root, "codex-mem"))
	for _, d := range ents {
		if strings.HasSuffix(d.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", d.Name())
		}
	}
}

func TestApplyHonoursCancelledContext(t *testing.T) {
	e := newEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.st.Apply(ctx, "bob", api.ApplyRequest{Reason: "r", Ops: []api.Op{{Op: api.OpWrite, Path: "codex-mem/x.md", SHA256: ptr(""), Content: "x"}}})
	if err == nil {
		t.Fatal("expected error")
	}
	if e.exists("codex-mem/x.md") {
		t.Fatal("file written despite cancelled context")
	}
}

func TestApplyWaitsForCrossProcessLockAndHonoursContext(t *testing.T) {
	e := newEnv(t, nil)
	f, err := os.OpenFile(filepath.Join(e.root, ".git", "obs-srv.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err = e.st.Apply(ctx, "bob", api.ApplyRequest{Reason: "r", Ops: []api.Op{{Op: api.OpWrite, Path: "codex-mem/x.md", SHA256: ptr(""), Content: "x"}}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	e.mustApply("bob", "after unlock", api.Op{Op: api.OpWrite, Path: "codex-mem/x.md", SHA256: ptr(""), Content: "x"})
}
