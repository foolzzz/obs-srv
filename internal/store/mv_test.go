package store

import (
	"context"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func mvOp(e *env, from, to string) api.Op {
	return api.Op{Op: api.OpMove, Path: from, To: to, SHA256: ptr(e.sha(from))}
}

func TestApplyMoveRewritesBacklinks(t *testing.T) {
	tests := []struct {
		name string
		src  string // content of codex-mem/notes/ref.md linking to codex-mem/garden/old.md
		want string
	}{
		{"plain link", "see [[old]]\n", "see [[new]]\n"},
		{"alias is kept", "see [[old|the tomato]]\n", "see [[new|the tomato]]\n"},
		{"fragment is kept", "see [[old#Watering]]\n", "see [[new#Watering]]\n"},
		{"block fragment is kept", "see [[old#^abc123]]\n", "see [[new#^abc123]]\n"},
		{"fragment and alias", "see [[old#Watering|water it]]\n", "see [[new#Watering|water it]]\n"},
		{"embed is kept", "![[old]]\n", "![[new]]\n"},
		{"escaped pipe in a table is kept", "| a | b |\n|---|---|\n| [[old\\|x]] | y |\n", "| a | b |\n|---|---|\n| [[new\\|x]] | y |\n"},
		{"path form becomes base name", "see [[codex-mem/garden/old]]\n", "see [[new]]\n"},
		{"several links, other links untouched", "[[old]] and [[other]] and [[old|b]] and [[old#h]]\n", "[[new]] and [[other]] and [[new|b]] and [[new#h]]\n"},
		{"unresolved link untouched", "[[ghost]] [[old]]\n", "[[ghost]] [[new]]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{
				"codex-mem/garden/old.md": "# Old\n",
				"codex-mem/other.md":      "o\n",
				"codex-mem/notes/ref.md":  tt.src,
			})
			e.snap = e.buildSnap()
			r := e.mustApply("bob", "rename", mvOp(e, "codex-mem/garden/old.md", "codex-mem/garden/new.md"))
			if got := e.read("codex-mem/notes/ref.md"); got != tt.want {
				t.Fatalf("ref.md = %q\nwant     %q", got, tt.want)
			}
			if e.exists("codex-mem/garden/old.md") || e.read("codex-mem/garden/new.md") != "# Old\n" {
				t.Fatal("file not moved")
			}
			if strings.Join(r.Rewritten, ",") != "codex-mem/notes/ref.md" {
				t.Fatalf("rewritten = %v", r.Rewritten)
			}
			if r.Results[0].Path != "codex-mem/garden/new.md" || r.Results[0].SHA256 != e.sha("codex-mem/garden/new.md") {
				t.Fatalf("results = %+v", r.Results)
			}
			if got := e.gitRun("show", "--name-only", "--no-renames", "--format=", "HEAD"); got != "codex-mem/garden/new.md\ncodex-mem/garden/old.md\ncodex-mem/notes/ref.md" {
				t.Fatalf("commit files = %q", got)
			}
			if e.gitRun("status", "--porcelain") != "" {
				t.Fatal("tree dirty after commit")
			}
		})
	}
}

func TestApplyMoveAmbiguousBaseNameUsesFullPath(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/a/old.md":    "o\n",
		"codex-mem/b/new.md":    "another note with the same base name\n",
		"codex-mem/ref.md":      "[[old]] [[old|x]] ![[old#h]]\n",
		"codex-mem/c/solo.md":   "s\n",
		"codex-mem/ref-two.md":  "[[solo]]\n",
		"codex-mem/d/unique.md": "u\n",
	})
	e.snap = e.buildSnap()
	e.mustApply("bob", "move", mvOp(e, "codex-mem/a/old.md", "codex-mem/a/new.md"))
	if got := e.read("codex-mem/ref.md"); got != "[[codex-mem/a/new]] [[codex-mem/a/new|x]] ![[codex-mem/a/new#h]]\n" {
		t.Fatalf("ref = %q", got)
	}
}

func TestApplyMoveBaseNameClashWithFileCreatedInSameBatch(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a/old.md": "o\n", "codex-mem/ref.md": "[[old]]\n"})
	e.snap = e.buildSnap()
	e.mustApply("bob", "batch",
		api.Op{Op: api.OpWrite, Path: "codex-mem/z/new.md", SHA256: ptr(""), Content: "z\n"},
		mvOp(e, "codex-mem/a/old.md", "codex-mem/a/new.md"))
	if got := e.read("codex-mem/ref.md"); got != "[[codex-mem/a/new]]\n" {
		t.Fatalf("ref = %q", got)
	}
}

func TestApplyMoveSelfLinkRewrittenInNewLocation(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/old.md": "# Old\nsee [[old#Old|me]]\n",
	})
	e.snap = e.buildSnap()
	r := e.mustApply("bob", "rename", mvOp(e, "codex-mem/old.md", "codex-mem/new.md"))
	if got := e.read("codex-mem/new.md"); got != "# Old\nsee [[new#Old|me]]\n" {
		t.Fatalf("new.md = %q", got)
	}
	if strings.Join(r.Rewritten, ",") != "codex-mem/new.md" {
		t.Fatalf("rewritten = %v", r.Rewritten)
	}
	if r.Results[0].SHA256 != e.sha("codex-mem/new.md") {
		t.Fatal("result sha is not the rewritten content's")
	}
}

func TestApplyMoveSkipsDenySpaceAndAliasLinks(t *testing.T) {
	spaces := append(space.Default(), space.Space{Name: "archive", Prefix: "archive/", Git: true, Write: space.WriteDeny})
	e := newEnvSpaces(t, map[string]string{
		"codex-mem/old.md":     "o\n",
		"archive/frozen.md":    "[[old]]\n",
		"codex-mem/alias.md":   "[[nickname]] [[old]]\n",
		"codex-mem/plain.md":   "[[old]]\n",
		"codex-mem/ghost.md":   "[[ghost]]\n",
		"codex-mem/ambig/x.md": "[[old]]\n",
	}, spaces)
	e.snap = e.buildSnap()
	// Mark the first link of alias.md as resolved through an alias.
	for i, l := range e.snap.In["codex-mem/old.md"] {
		if l.Source == "codex-mem/alias.md" && l.Raw == "[[nickname]]" {
			e.snap.In["codex-mem/old.md"][i].Resolution.Kind = index.ViaAlias
		}
	}
	// buildSnap does not resolve [[nickname]]; add the alias link by hand.
	e.snap.In["codex-mem/old.md"] = append(e.snap.In["codex-mem/old.md"], index.ResolvedLink{
		Link:       e.snap.Out["codex-mem/alias.md"][0].Link,
		Source:     "codex-mem/alias.md",
		Resolution: index.Resolution{Kind: index.ViaAlias, Path: "codex-mem/old.md"},
	})
	r := e.mustApply("bob", "rename", mvOp(e, "codex-mem/old.md", "codex-mem/new.md"))
	if e.read("archive/frozen.md") != "[[old]]\n" {
		t.Fatal("deny space file was rewritten")
	}
	if got := e.read("codex-mem/alias.md"); got != "[[nickname]] [[new]]\n" {
		t.Fatalf("alias.md = %q", got)
	}
	if e.read("codex-mem/plain.md") != "[[new]]\n" || e.read("codex-mem/ghost.md") != "[[ghost]]\n" {
		t.Fatal("unexpected rewrite result")
	}
	for _, p := range r.Rewritten {
		if strings.HasPrefix(p, "archive/") {
			t.Fatalf("rewritten includes deny space: %v", r.Rewritten)
		}
	}
}

func TestApplyMoveStaleIndexIsConflict(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/old.md": "o\n", "codex-mem/ref.md": "[[old]]\n"})
	e.snap = e.buildSnap()
	writeFile(t, e.root, "codex-mem/ref.md", "intro added elsewhere\n[[old]]\n")
	// Keep the tree clean for the store: the dirty ref.md would be committed as external.
	head := e.head()
	_, err := e.apply("bob", "rename", mvOp(e, "codex-mem/old.md", "codex-mem/new.md"))
	ae := wantCode(t, err, api.CodeConflict)
	if !strings.Contains(ae.Message, "index is stale") {
		t.Fatalf("message = %q", ae.Message)
	}
	if !e.exists("codex-mem/old.md") || e.exists("codex-mem/new.md") || e.head() != head {
		t.Fatal("state changed on failure")
	}
	if e.read("codex-mem/ref.md") != "intro added elsewhere\n[[old]]\n" {
		t.Fatal("ref.md modified")
	}
}

func TestApplyMoveFailures(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/a.md": "a\n", "codex-mem/b.md": "b\n"})
	e.snap = e.buildSnap()
	tests := []struct {
		name string
		op   api.Op
		code api.ErrorCode
	}{
		{"target exists", mvOp(e, "codex-mem/a.md", "codex-mem/b.md"), api.CodeConflict},
		{"missing source", api.Op{Op: api.OpMove, Path: "codex-mem/zzz.md", To: "codex-mem/c.md", SHA256: ptr("x")}, api.CodeNotFound},
		{"sha missing", api.Op{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/c.md"}, api.CodeConflict},
		{"sha mismatch", api.Op{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/c.md", SHA256: ptr("bad")}, api.CodeConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.apply("bob", "mv", tt.op)
			wantCode(t, err, tt.code)
			if !e.exists("codex-mem/a.md") || e.exists("codex-mem/c.md") {
				t.Fatal("files changed")
			}
		})
	}
}

func TestApplyMoveCreatesParentDirectoriesAndMovesAcrossSpaces(t *testing.T) {
	e := newEnv(t, map[string]string{"inbox/clip.md": "clip\n", "codex-mem/ref.md": "[[clip]]\n"})
	e.snap = e.buildSnap()
	r := e.mustApply("bob", "promote clip", mvOp(e, "inbox/clip.md", "codex-mem/clips/2026/clip.md"))
	if e.exists("inbox/clip.md") || e.read("codex-mem/clips/2026/clip.md") != "clip\n" {
		t.Fatal("move failed")
	}
	if e.read("codex-mem/ref.md") != "[[clip]]\n" {
		t.Fatalf("ref = %q", e.read("codex-mem/ref.md"))
	}
	if len(r.Rewritten) != 0 {
		t.Fatalf("rewritten = %v", r.Rewritten)
	}
	if got := e.gitRun("show", "--name-only", "--no-renames", "--format=", "HEAD"); got != "codex-mem/clips/2026/clip.md" {
		t.Fatalf("commit files = %q", got)
	}
}

func TestApplyTwoMovesRewritingTheSameSource(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/one.md": "1\n",
		"codex-mem/two.md": "2\n",
		"codex-mem/ref.md": "first [[one]] then [[two|second]] and [[one#h]] end\n",
	})
	e.snap = e.buildSnap()
	r := e.mustApply("bob", "reorganise",
		mvOp(e, "codex-mem/one.md", "codex-mem/dir/uno-long-name.md"),
		mvOp(e, "codex-mem/two.md", "codex-mem/dir/dos.md"))
	if got := e.read("codex-mem/ref.md"); got != "first [[uno-long-name]] then [[dos|second]] and [[uno-long-name#h]] end\n" {
		t.Fatalf("ref = %q", got)
	}
	if strings.Join(r.Rewritten, ",") != "codex-mem/ref.md" {
		t.Fatalf("rewritten = %v", r.Rewritten)
	}
}

func TestApplyMoveAfterEditingBacklinkSourceInSameBatchIsConflict(t *testing.T) {
	e := newEnv(t, map[string]string{"codex-mem/old.md": "o\n", "codex-mem/ref.md": "[[old]]\n"})
	e.snap = e.buildSnap()
	_, err := e.apply("bob", "batch",
		api.Op{Op: api.OpAppend, Path: "codex-mem/ref.md", Text: "more"},
		mvOp(e, "codex-mem/old.md", "codex-mem/new.md"))
	wantCode(t, err, api.CodeConflict)
	if e.read("codex-mem/ref.md") != "[[old]]\n" || !e.exists("codex-mem/old.md") {
		t.Fatal("state changed on failure")
	}
}

func TestApplyMoveRewritesLinksUsingRealIndex(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/garden/old.md": "# Old\n## Water\nsee [[codex-mem/garden/old#Water]]\n",
		"codex-mem/ref.md":        "---\ntitle: x\n---\n[[old|alias]] and ![[old#Water]]\n\n| a |\n|---|\n| [[old\\|cell]] |\n\n```\n[[old]]\n```\n",
		"codex-mem/other/old.md":  "different note, ambiguous name\n",
	})
	ix := index.New(e.root, e.spaces)
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.st.snap = ix.Current
	// Two notes are called "old": link [[old]] is ambiguous, so use the unambiguous path form in a fresh file.
	e.mustApply("bob", "add path link", api.Op{Op: api.OpWrite, Path: "codex-mem/pl.md", SHA256: ptr(""), Content: "[[codex-mem/garden/old]]\n"})
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	refBefore := e.read("codex-mem/ref.md")
	r := e.mustApply("bob", "rename", mvOp(e, "codex-mem/garden/old.md", "codex-mem/garden/young.md"))
	if got := e.read("codex-mem/pl.md"); got != "[[young]]\n" {
		t.Fatalf("pl.md = %q", got)
	}
	if e.read("codex-mem/ref.md") != refBefore {
		t.Fatal("ambiguous links must not be rewritten")
	}
	if got := e.read("codex-mem/garden/young.md"); got != "# Old\n## Water\nsee [[young#Water]]\n" {
		t.Fatalf("young.md = %q", got)
	}
	if strings.Join(r.Rewritten, ",") != "codex-mem/garden/young.md,codex-mem/pl.md" {
		t.Fatalf("rewritten = %v", r.Rewritten)
	}
}

func TestApplyMoveRewritesOnlyLinksThatTieBreakToTheMovedNote(t *testing.T) {
	e := newEnv(t, map[string]string{
		"codex-mem/a/old.md": "o\n",
		"codex-mem/b/old.md": "other note with the same name\n",
		"codex-mem/a/ref.md": "[[old]]\n",
		"codex-mem/b/ref.md": "[[old]]\n",
	})
	e.snap = e.buildSnap()
	// The test snapshot resolves bare names only when unique; mirror what the
	// real index does by attaching the tie-break result to each link.
	for src, dir := range map[string]string{"codex-mem/a/ref.md": "a", "codex-mem/b/ref.md": "b"} {
		l := e.snap.Out[src][0]
		l.Resolution = index.Resolution{Kind: index.Resolved, Path: "codex-mem/" + dir + "/old.md",
			Candidates: []string{"codex-mem/a/old.md", "codex-mem/b/old.md"}}
		e.snap.Out[src][0] = l
		e.snap.In[l.Resolution.Path] = append(e.snap.In[l.Resolution.Path], l)
	}
	e.mustApply("bob", "move", mvOp(e, "codex-mem/a/old.md", "codex-mem/a/new.md"))
	if got := e.read("codex-mem/a/ref.md"); got != "[[new]]\n" {
		t.Fatalf("a/ref = %q", got)
	}
	if got := e.read("codex-mem/b/ref.md"); got != "[[old]]\n" {
		t.Fatalf("b/ref = %q, want it untouched", got)
	}
}
