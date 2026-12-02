package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func initHistoryRepo(t *testing.T) (*gitx.Git, *fixture) {
	t.Helper()
	dir := t.TempDir()
	g := gitx.New(dir)
	if _, err := g.Run(context.Background(), "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(d *Deps) {
		d.Git = g
		d.Root = dir
	})
	return g, f
}

func writeRepoFile(t *testing.T, g *gitx.Git, rel string, content []byte) {
	t.Helper()
	p := filepath.Join(g.Root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestHistoryRequiresCallerAndReadyIndex(t *testing.T) {
	_, f := initHistoryRepo(t)
	ctx := context.Background()

	_, err := f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/a.md"})
	wantCode(t, err, api.CodeUnauthorized)
	_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/a.md", Commit: "abcd"})
	wantCode(t, err, api.CodeUnauthorized)
	_, err = f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{Path: "codex-mem/a.md", From: "abcd"})
	wantCode(t, err, api.CodeUnauthorized)

	f.ix.snap = nil
	authed := asCaller("alice")
	_, err = f.svc.History(authed, api.HistoryRequest{Path: "codex-mem/a.md"})
	wantCode(t, err, api.CodeNotReady)
	_, err = f.svc.HistoryRead(authed, api.HistoryReadRequest{Path: "codex-mem/a.md", Commit: "abcd"})
	wantCode(t, err, api.CodeNotReady)
	_, err = f.svc.HistoryDiff(authed, api.HistoryDiffRequest{Path: "codex-mem/a.md", From: "abcd"})
	wantCode(t, err, api.CodeNotReady)
}

func TestHistoryRejectsInvalidPathsAndUntrackedSpaces(t *testing.T) {
	_, f := initHistoryRepo(t)
	ctx := asCaller("alice")

	tests := []struct {
		name string
		path string
		code api.ErrorCode
	}{
		{"empty path", "", api.CodeBadRequest},
		{"absolute path", "/etc/passwd", api.CodeBadRequest},
		{"traversal", "codex-mem/../../a.md", api.CodeBadRequest},
		{"hidden dir", ".obsidian/app.json", api.CodeForbidden},
		{"git dir", ".git/config", api.CodeForbidden},
		{"untracked inbox space", "inbox/clip.md", api.CodeNotFound},
		{"untracked generated space", "generated/report/out.md", api.CodeNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.svc.History(ctx, api.HistoryRequest{Path: tc.path})
			wantCode(t, err, tc.code)
			_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: tc.path, Commit: "abcd"})
			wantCode(t, err, tc.code)
			_, err = f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{Path: tc.path, From: "abcd"})
			wantCode(t, err, tc.code)
		})
	}

	// Untracked space error message explains why there is no history.
	_, err := f.svc.History(ctx, api.HistoryRequest{Path: "inbox/clip.md"})
	if err == nil || !strings.Contains(err.Error(), "inbox") || !strings.Contains(err.Error(), "git") {
		t.Errorf("untracked space err = %v", err)
	}

	// Vault without a git repo reports not_found.
	noGit := newFixture(t, nil)
	_, err = noGit.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/a.md"})
	wantCode(t, err, api.CodeNotFound)
}

func TestHistoryLifecycleRenameAndDeletedFile(t *testing.T) {
	g, f := initHistoryRepo(t)
	ctx := asCaller("alice")

	v1 := "# Sourdough\n\nMix flour and water.\nLet it rest.\nFold every hour.\n"
	writeRepoFile(t, g, "codex-mem/bread.md", []byte(v1))
	c1, err := g.Commit(ctx, []string{"codex-mem/bread.md"}, "alice", "add sourdough note")
	if err != nil {
		t.Fatal(err)
	}

	v2 := v1 + "Bake in a Dutch oven.\n"
	writeRepoFile(t, g, "codex-mem/bread.md", []byte(v2))
	c2, err := g.Commit(ctx, []string{"codex-mem/bread.md"}, "alice", "add baking step")
	if err != nil {
		t.Fatal(err)
	}

	// Rename to a new path.
	if err := os.Remove(filepath.Join(g.Root, "codex-mem", "bread.md")); err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, g, "codex-mem/sourdough.md", []byte(v2))
	c3, err := g.Commit(ctx, []string{"codex-mem/bread.md", "codex-mem/sourdough.md"}, "bob", "rename to sourdough")
	if err != nil {
		t.Fatal(err)
	}

	v4 := v2 + "Cool on a rack.\n"
	writeRepoFile(t, g, "codex-mem/sourdough.md", []byte(v4))
	c4, err := g.Commit(ctx, []string{"codex-mem/sourdough.md"}, "bob", "add cooling note")
	if err != nil {
		t.Fatal(err)
	}

	// Delete the file so we also cover history of a deleted file.
	if err := os.Remove(filepath.Join(g.Root, "codex-mem", "sourdough.md")); err != nil {
		t.Fatal(err)
	}
	c5, err := g.Commit(ctx, []string{"codex-mem/sourdough.md"}, "carol", "archive recipe")
	if err != nil {
		t.Fatal(err)
	}

	// Full history of deleted file follows the rename.
	resp, err := f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/sourdough.md"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Path != "codex-mem/sourdough.md" || len(resp.Entries) != 5 {
		t.Fatalf("History = %+v", resp)
	}
	wantChanges := []struct {
		hash, change, oldPath string
	}{
		{c5, "D", ""},
		{c4, "M", ""},
		{c3, "R", "codex-mem/bread.md"},
		{c2, "M", ""},
		{c1, "A", ""},
	}
	for i, w := range wantChanges {
		got := resp.Entries[i]
		if got.Hash != w.hash || got.Change != w.change || got.OldPath != w.oldPath {
			t.Errorf("entry[%d] = %+v, want %+v", i, got, w)
		}
	}

	// Limit is honoured.
	limited, err := f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/sourdough.md", Limit: 2})
	if err != nil || len(limited.Entries) != 2 {
		t.Fatalf("limited History = %+v, err = %v", limited, err)
	}

	// Empty history returns not_found.
	_, err = f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/never-existed.md"})
	wantCode(t, err, api.CodeNotFound)

	// HistoryRead before rename resolves the old path and returns full commit hash + sha256.
	readOld, err := f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/sourdough.md", Commit: c1[:7]})
	if err != nil {
		t.Fatal(err)
	}
	if readOld.Path != "codex-mem/sourdough.md" || readOld.Commit != c1 || readOld.Content != v1 || readOld.SHA256 != sha256Hex(v1) {
		t.Fatalf("HistoryRead(c1) = %+v", readOld)
	}

	// HistoryRead after rename (still deleted at HEAD).
	readNew, err := f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/sourdough.md", Commit: c4[:8]})
	if err != nil {
		t.Fatal(err)
	}
	if readNew.Commit != c4 || readNew.Content != v4 || readNew.SHA256 != sha256Hex(v4) {
		t.Fatalf("HistoryRead(c4) = %+v", readNew)
	}

	// HistoryRead at the deletion commit returns not_found.
	_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/sourdough.md", Commit: c5})
	wantCode(t, err, api.CodeNotFound)
}

func TestHistoryReadRejectsInvalidUTF8AndBadCommits(t *testing.T) {
	g, f := initHistoryRepo(t)
	ctx := asCaller("alice")

	writeRepoFile(t, g, "codex-mem/raw.bin", []byte{0xff, 0xfe, 0x00, 0x80})
	cBin, err := g.Commit(ctx, []string{"codex-mem/raw.bin"}, "alice", "add binary")
	if err != nil {
		t.Fatal(err)
	}

	_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/raw.bin", Commit: cBin})
	wantCode(t, err, api.CodeBadRequest)

	for _, bad := range []string{"", "--output=x", "HEAD~1", "abc", strings.Repeat("a", 41)} {
		_, err := f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/raw.bin", Commit: bad})
		wantCode(t, err, api.CodeBadRequest)
	}

	_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/raw.bin", Commit: "deadbeef"})
	wantCode(t, err, api.CodeNotFound)
}

func TestHistoryDiffCommitsAndWorkTree(t *testing.T) {
	g, f := initHistoryRepo(t)
	ctx := asCaller("alice")

	writeRepoFile(t, g, "codex-mem/garden.md", []byte("tomatoes\n"))
	c1, err := g.Commit(ctx, []string{"codex-mem/garden.md"}, "alice", "v1")
	if err != nil {
		t.Fatal(err)
	}

	writeRepoFile(t, g, "codex-mem/garden.md", []byte("tomatoes\nbasil\n"))
	c2, err := g.Commit(ctx, []string{"codex-mem/garden.md"}, "alice", "v2")
	if err != nil {
		t.Fatal(err)
	}

	// Commit-to-commit diff with abbreviated hashes.
	resp, err := f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{
		Path: "codex-mem/garden.md",
		From: c1[:7],
		To:   c2[:7],
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Path != "codex-mem/garden.md" || resp.From != c1 || resp.To != c2 || !strings.Contains(resp.Diff, "+basil") {
		t.Fatalf("HistoryDiff(c1..c2) = %+v", resp)
	}

	// Diff against work tree (empty To).
	writeRepoFile(t, g, "codex-mem/garden.md", []byte("tomatoes\nbasil\nmint\n"))
	wtResp, err := f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{
		Path: "codex-mem/garden.md",
		From: c1[:7],
	})
	if err != nil {
		t.Fatal(err)
	}
	if wtResp.From != c1 || wtResp.To != "" || !strings.Contains(wtResp.Diff, "+mint") {
		t.Fatalf("HistoryDiff(c1..wt) = %+v", wtResp)
	}

	// Validation and unknown commits.
	badReqs := []api.HistoryDiffRequest{
		{Path: "codex-mem/garden.md"},
		{Path: "codex-mem/garden.md", From: "--output=x"},
		{Path: "codex-mem/garden.md", From: "HEAD~1"},
		{Path: "codex-mem/garden.md", From: c1, To: "--output=x"},
		{Path: "codex-mem/garden.md", From: c1, To: "ab"},
	}
	for _, req := range badReqs {
		_, err := f.svc.HistoryDiff(ctx, req)
		wantCode(t, err, api.CodeBadRequest)
	}

	_, err = f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{Path: "codex-mem/garden.md", From: "deadbeef"})
	wantCode(t, err, api.CodeNotFound)
	_, err = f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{Path: "codex-mem/garden.md", From: c1, To: "deadbeef"})
	wantCode(t, err, api.CodeNotFound)
}

type failingHistoryGit struct {
	err       error
	lastLimit int
}

func (f *failingHistoryGit) Head(context.Context) (string, error) { return "", nil }
func (f *failingHistoryGit) Log(context.Context, time.Time, string) ([]gitx.LogEntry, error) {
	return nil, nil
}
func (f *failingHistoryGit) ResolveCommit(context.Context, string) (string, error) {
	return "", f.err
}
func (f *failingHistoryGit) FileLog(_ context.Context, _ string, limit int) ([]gitx.FileLogEntry, error) {
	f.lastLimit = limit
	return nil, f.err
}
func (f *failingHistoryGit) ShowAt(context.Context, string, string) ([]byte, bool, error) {
	return nil, false, f.err
}
func (f *failingHistoryGit) DiffFile(context.Context, string, string, string) (string, error) {
	return "", f.err
}

func TestHistoryMasksInternalGitErrorsAndClampsLimit(t *testing.T) {
	fg := &failingHistoryGit{err: errors.New("fatal: /secret/disk/error")}
	f := newFixture(t, func(d *Deps) { d.Git = fg })
	ctx := asCaller("alice")

	// Default and max limit clamping.
	_, err := f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/a.md"})
	wantCode(t, err, api.CodeInternal)
	if fg.lastLimit != 20 {
		t.Errorf("default limit = %d, want 20", fg.lastLimit)
	}
	if strings.Contains(err.Error(), "/secret/disk") {
		t.Errorf("internal detail leaked: %v", err)
	}

	_, _ = f.svc.History(ctx, api.HistoryRequest{Path: "codex-mem/a.md", Limit: 999})
	if fg.lastLimit != 200 {
		t.Errorf("clamped limit = %d, want 200", fg.lastLimit)
	}

	_, err = f.svc.HistoryRead(ctx, api.HistoryReadRequest{Path: "codex-mem/a.md", Commit: "abcd"})
	wantCode(t, err, api.CodeInternal)
	_, err = f.svc.HistoryDiff(ctx, api.HistoryDiffRequest{Path: "codex-mem/a.md", From: "abcd"})
	wantCode(t, err, api.CodeInternal)
}
