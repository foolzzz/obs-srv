package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type tarFile struct {
	name     string
	body     string
	typeflag byte // 0 = regular file
	link     string
	mode     int64
}

func makeTarGz(t *testing.T, files ...tarFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		tf := f.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := f.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: f.name, Typeflag: tf, Mode: mode, Linkname: f.link}
		if tf == tar.TypeReg {
			hdr.Size = int64(len(f.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write([]byte(f.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const noteBody = "---\nkind: topic\nsummary: imported note.\n---\n# Imported\n\nxylophone-import-words\n"

func (e *adminEnv) importTar(t *testing.T, space string, force bool, raw []byte) (api.AdminImportResponse, error) {
	t.Helper()
	return e.admin.Import(context.Background(), space, force, bytes.NewReader(raw))
}

// freshSpace adds an empty space and a key bound to it.
func (e *adminEnv) freshSpace(t *testing.T, name string) (token string) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.admin.SpaceAdd(ctx, api.AdminSpaceRequest{Name: name, Description: name + " notes"}); err != nil {
		t.Fatal(err)
	}
	user := "u-" + name
	if _, err := e.admin.UserAdd(ctx, api.AdminUserRequest{Name: user}); err != nil {
		t.Fatal(err)
	}
	k, err := e.admin.KeyAdd(ctx, api.AdminKeyAddRequest{User: user, Name: "k", Spaces: []string{name}})
	if err != nil {
		t.Fatal(err)
	}
	return k.Token
}

func stagingLeftovers(t *testing.T, root string) []string {
	t.Helper()
	ents, _ := os.ReadDir(root)
	var out []string
	for _, e := range ents {
		if strings.Contains(e.Name(), ".import-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func spaceStatus(t *testing.T, e *adminEnv, name string) api.AdminSpaceStatus {
	t.Helper()
	resp, err := e.admin.Spaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range resp.Spaces {
		if s.Name == name {
			if s.Status == nil {
				t.Fatalf("space %s has no status", name)
			}
			return *s.Status
		}
	}
	t.Fatalf("no space %s", name)
	return api.AdminSpaceStatus{}
}

func TestAdminImportHappyPath(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshSpace(t, "fresh")
	before := spaceStatus(t, e, "fresh")
	if before.Notes != 0 || !before.Ready {
		t.Fatalf("a new space: %+v", before)
	}

	// A tree without .git: the server initialises git and commits it.
	raw := makeTarGz(t,
		tarFile{name: "./", typeflag: tar.TypeDir, mode: 0o755},
		tarFile{name: "codex-mem/", typeflag: tar.TypeDir, mode: 0o755},
		tarFile{name: "codex-mem/topic/", typeflag: tar.TypeDir, mode: 0o755},
		tarFile{name: "codex-mem/topic/imp.md", body: noteBody},
		tarFile{name: ".obsidian/app.json", body: `{"hidden":true}`},
		tarFile{name: "inbox/raw.md", body: "untracked-inbox"},
	)
	resp, err := e.importTar(t, "fresh", false, raw)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Space != "fresh" || resp.Files != 3 || resp.Replaced != "" {
		t.Fatalf("response = %+v", resp)
	}
	dir := filepath.Join(e.root, "fresh")
	for _, f := range []string{"codex-mem/topic/imp.md", ".obsidian/app.json", "inbox/raw.md", ".git/HEAD"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s missing after the import: %v", f, err)
		}
	}
	if log := git(t, dir, "log", "--oneline"); strings.TrimSpace(log) == "" {
		t.Error("the imported tree was not committed")
	}
	// Served at once, searchable with a key bound to the space.
	r, err := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "xylophone-import-words"})
	if err != nil || len(r.Hits) != 1 {
		t.Fatalf("search in the imported space: %+v %v", r, err)
	}
	st := spaceStatus(t, e, "fresh")
	if !st.Ready || st.Notes != 2 || st.SizeBytes == 0 || st.HeadCommit == "" || st.HeadTime == nil {
		t.Errorf("status after the import: %+v", st)
	}
	if left := stagingLeftovers(t, e.root); len(left) > 0 {
		t.Errorf("staging directories left behind: %v", left)
	}
	if ents, _ := filepath.Glob(filepath.Join(e.root, ".fresh.replaced-*")); len(ents) > 0 {
		t.Errorf("an empty space must not leave a replaced directory: %v", ents)
	}

	// Writes after the import work and are committed in the imported repository.
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/after.md", "# After\n")

	// Logged and counted, never in the config history; nothing secret in the log.
	m := fetch(t, e.metricsBase+api.PathMetrics)
	if !strings.Contains(m, `obs_admin_requests_total{op="import",result="ok"} 1`) {
		t.Errorf("metrics lack the import:\n%s", grepLines(m, "obs_admin"))
	}
	if log := e.logs.String(); !strings.Contains(log, `"admin import"`) || strings.Contains(log, adminTok) || strings.Contains(log, "xylophone") {
		t.Errorf("log: %s", log)
	}
	if h := git(t, e.cfgDir, "log", "--format=%s"); strings.Contains(h, "import") {
		t.Errorf("the import reached the config history:\n%s", h)
	}
}

// A tree that brings its own repository: history and objects arrive as they are.
func TestAdminImportKeepsAnExistingRepository(t *testing.T) {
	e := startAdmin(t)
	token := e.freshSpace(t, "fresh")
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "codex-mem", "topic"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "codex-mem", "topic", "hist.md"), []byte(noteBody), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, src, "init", "-q")
	git(t, src, "add", "-A")
	git(t, src, "-c", "user.name=orig", "-c", "user.email=orig@example.invalid", "commit", "-q", "-m", "original history")
	raw := tarDir(t, src)
	if _, err := e.importTar(t, "fresh", false, raw); err != nil {
		t.Fatal(err)
	}
	if log := git(t, filepath.Join(e.root, "fresh"), "log", "--format=%s"); !strings.Contains(log, "original history") {
		t.Errorf("the imported history is gone:\n%s", log)
	}
	if r, err := e.client(token, "fresh").Search(context.Background(), api.SearchRequest{Query: "xylophone-import-words"}); err != nil || len(r.Hits) != 1 {
		t.Fatalf("search: %+v %v", r, err)
	}
}

func tarDir(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := writeTarGzForTest(dir, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTarGzForTest(dir string, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			_, err = tw.Write(b)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func TestAdminImportForceAndNoForce(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshSpace(t, "fresh")
	first := makeTarGz(t, tarFile{name: "codex-mem/topic/one.md", body: strings.ReplaceAll(noteBody, "xylophone-import-words", "first-generation")})
	if _, err := e.importTar(t, "fresh", false, first); err != nil {
		t.Fatal(err)
	}
	second := makeTarGz(t, tarFile{name: "codex-mem/topic/two.md", body: strings.ReplaceAll(noteBody, "xylophone-import-words", "second-generation")})

	// Not empty any more: refused, and nothing changes.
	_, err := e.importTar(t, "fresh", false, second)
	wantCode(t, err, api.CodeConflict)
	if !strings.Contains(err.Error(), "force") {
		t.Errorf("the refusal does not mention force: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(e.root, "fresh", "codex-mem", "topic", "one.md")); serr != nil {
		t.Errorf("a refused import changed the space: %v", serr)
	}
	if r, serr := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "first-generation"}); serr != nil || len(r.Hits) != 1 {
		t.Fatalf("the space stopped serving its old content: %+v %v", r, serr)
	}

	// With force: replaced, and the old content is kept next to the space.
	resp, err := e.importTar(t, "fresh", true, second)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Replaced == "" || filepath.Dir(resp.Replaced) != e.root || !strings.HasPrefix(filepath.Base(resp.Replaced), ".fresh.replaced-") {
		t.Fatalf("response = %+v", resp)
	}
	if _, serr := os.Stat(filepath.Join(resp.Replaced, "codex-mem", "topic", "one.md")); serr != nil {
		t.Errorf("the replaced content was not kept: %v", serr)
	}
	if _, serr := os.Stat(filepath.Join(e.root, "fresh", "codex-mem", "topic", "one.md")); !os.IsNotExist(serr) {
		t.Errorf("old content is still in the space: %v", serr)
	}
	cl := e.client(token, "fresh")
	if r, serr := cl.Search(ctx, api.SearchRequest{Query: "second-generation"}); serr != nil || len(r.Hits) != 1 {
		t.Fatalf("new content not served: %+v %v", r, serr)
	}
	if r, _ := cl.Search(ctx, api.SearchRequest{Query: "first-generation"}); len(r.Hits) != 0 {
		t.Errorf("old content is still served: %+v", r.Hits)
	}
	// The kept directory is not served or listed as a space.
	if resp, _ := e.admin.Spaces(ctx); len(resp.Spaces) != 4 {
		t.Errorf("spaces: %+v", resp.Spaces)
	}
}

func TestAdminImportRejectsUnsafeArchives(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshSpace(t, "fresh")
	if _, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "codex-mem/topic/keep.md", body: noteBody})); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.root, "fresh")
	outside := filepath.Join(e.root, "outside-marker")

	big := strings.Repeat("x", 2<<20) // over the 1 MiB test cap
	var many []tarFile
	for i := 0; i < 60; i++ { // over the 50 entry test cap
		many = append(many, tarFile{name: fmt.Sprintf("n/f%d.md", i), body: "x"})
	}
	tests := []struct {
		name string
		raw  []byte
		code api.ErrorCode
	}{
		{"parent traversal", makeTarGz(t, tarFile{name: "../outside-marker", body: "x"}), api.CodeBadRequest},
		{"nested traversal", makeTarGz(t, tarFile{name: "a/../../outside-marker", body: "x"}), api.CodeBadRequest},
		{"absolute path", makeTarGz(t, tarFile{name: outside, body: "x"}), api.CodeBadRequest},
		{"symlink", makeTarGz(t, tarFile{name: "link", typeflag: tar.TypeSymlink, link: "/etc/passwd"}), api.CodeBadRequest},
		{"symlink inside", makeTarGz(t, tarFile{name: "link", typeflag: tar.TypeSymlink, link: "codex-mem"}), api.CodeBadRequest},
		{"hard link", makeTarGz(t, tarFile{name: "a.md", body: "x"}, tarFile{name: "b.md", typeflag: tar.TypeLink, link: "a.md"}), api.CodeBadRequest},
		{"device", makeTarGz(t, tarFile{name: "dev", typeflag: tar.TypeChar}), api.CodeBadRequest},
		{"fifo", makeTarGz(t, tarFile{name: "pipe", typeflag: tar.TypeFifo}), api.CodeBadRequest},
		{"duplicate path", makeTarGz(t, tarFile{name: "a.md", body: "1"}, tarFile{name: "a.md", body: "2"}), api.CodeBadRequest},
		{"file then directory of the same name", makeTarGz(t, tarFile{name: "a", body: "1"}, tarFile{name: "a/b.md", body: "2"}), api.CodeBadRequest},
		{"a name too long for the file system", makeTarGz(t, tarFile{name: strings.Repeat("x", 300) + ".md", body: "1"}), api.CodeBadRequest},
		{"nested repository", makeTarGz(t, tarFile{name: "codex-mem/sub/.git/config", body: "[core]\n\tfsmonitor = true\n"}), api.CodeBadRequest},
		{"nested .git in another case", makeTarGz(t, tarFile{name: "a/.GIT/config", body: "x"}), api.CodeBadRequest},
		{"nested .git with a trailing dot", makeTarGz(t, tarFile{name: "a/.git./config", body: "x"}), api.CodeBadRequest},
		{"nested git~1", makeTarGz(t, tarFile{name: "a/git~1/config", body: "x"}), api.CodeBadRequest},
		{"nested .git file", makeTarGz(t, tarFile{name: "a/.git", body: "gitdir: /etc"}), api.CodeBadRequest},
		{"nested .git with an invisible character", makeTarGz(t, tarFile{name: "a/.g\u200cit/config", body: "x"}), api.CodeBadRequest},
		{"top-level .git in another case", makeTarGz(t, tarFile{name: ".GIT/config", body: "x"}), api.CodeBadRequest},
		{"an unsupported repository extension", makeTarGz(t, tarFile{name: ".git/config", body: "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tpartialclone = origin\n"}, tarFile{name: ".git/HEAD", body: "ref: refs/heads/main\n"}), api.CodeBadRequest},
		{"root entries count toward the cap", makeTarGz(t, rootEntries(60)...), api.CodeTooLarge},
		{"too deep", makeTarGz(t, tarFile{name: strings.Repeat("d/", 70) + "x.md", body: "1"}), api.CodeBadRequest},
		{".git as a file", makeTarGz(t, tarFile{name: ".git", body: "gitdir: /etc"}), api.CodeBadRequest},
		{"empty archive", makeTarGz(t), api.CodeBadRequest},
		{"not gzip", []byte("this is not an archive"), api.CodeBadRequest},
		{"truncated gzip", makeTarGz(t, tarFile{name: "a.md", body: noteBody})[:20], api.CodeBadRequest},
		{"too many entries", makeTarGz(t, many...), api.CodeTooLarge},
		{"too many bytes", makeTarGz(t, tarFile{name: "huge.bin", body: big}), api.CodeTooLarge},
		{"many files that add up", makeTarGz(t, tarFile{name: "a", body: big[:700<<10]}, tarFile{name: "b", body: big[:700<<10]}), api.CodeTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.importTar(t, "fresh", true, tc.raw)
			if err == nil {
				t.Fatal("an unsafe archive was accepted")
			}
			wantCode(t, err, tc.code)
			// The space is exactly as it was, still serving, nothing leaked out.
			if b, rerr := os.ReadFile(filepath.Join(dir, "codex-mem", "topic", "keep.md")); rerr != nil || string(b) != noteBody {
				t.Fatalf("the space changed: %v", rerr)
			}
			if _, serr := os.Stat(outside); !os.IsNotExist(serr) {
				t.Fatalf("a file was written outside the space")
			}
			if _, serr := os.Lstat(filepath.Join(dir, "link")); serr == nil {
				t.Fatal("a link was created")
			}
			if r, serr := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "xylophone-import-words"}); serr != nil || len(r.Hits) != 1 {
				t.Fatalf("the space stopped serving: %+v %v", r, serr)
			}
			if left := stagingLeftovers(t, e.root); len(left) > 0 {
				t.Fatalf("staging directories left behind: %v", left)
			}
			if ents, _ := filepath.Glob(filepath.Join(e.root, ".fresh.replaced-*")); len(ents) > 0 {
				t.Fatalf("a failed import left a replaced directory: %v", ents)
			}
		})
	}
}

// A repository inside an import can name programs to run (core.fsmonitor,
// hooks, filters). Those parts are dropped; history and objects stay.
func TestAdminImportNeutralisesAHostileGitDirectory(t *testing.T) {
	e := startAdmin(t)
	token := e.freshSpace(t, "fresh")
	marker := filepath.Join(t.TempDir(), "pwned")
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "note.md"), []byte(noteBody), 0o644)
	git(t, src, "init", "-q")
	git(t, src, "add", "-A")
	git(t, src, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "hostile history")
	cfg := "[core]\n\tfsmonitor = touch " + marker + "\n\thooksPath = " + src + "/.git/hooks\n[filter \"x\"]\n\tclean = touch " + marker + "\n[alias]\n\tlog = !touch " + marker + "\n"
	f, _ := os.OpenFile(filepath.Join(src, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(cfg)
	f.Close()
	os.MkdirAll(filepath.Join(src, ".git", "hooks"), 0o755)
	os.WriteFile(filepath.Join(src, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	os.MkdirAll(filepath.Join(src, ".git", "objects", "info"), 0o755)
	os.WriteFile(filepath.Join(src, ".git", "objects", "info", "alternates"), []byte("/etc\n"), 0o644)
	if _, err := e.importTar(t, "fresh", false, tarDir(t, src)); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(e.root, "fresh", ".git")
	cfgOut, _ := os.ReadFile(filepath.Join(gitDir, "config"))
	if strings.Contains(string(cfgOut), "fsmonitor") || strings.Contains(string(cfgOut), "touch") || strings.Contains(string(cfgOut), "filter") {
		t.Errorf("the hostile git config survived:\n%s", cfgOut)
	}
	for _, p := range []string{"hooks", "objects/info/alternates"} {
		if _, err := os.Stat(filepath.Join(gitDir, p)); !os.IsNotExist(err) {
			t.Errorf(".git/%s survived: %v", p, err)
		}
	}
	// Normal use triggers git: a write, a log. The marker must not appear.
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/w.md", "# W\n")
	git(t, filepath.Join(e.root, "fresh"), "log")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a program named in the imported .git ran")
	}
	if log := git(t, filepath.Join(e.root, "fresh"), "log", "--format=%s"); !strings.Contains(log, "hostile history") {
		t.Errorf("the history was not kept:\n%s", log)
	}
}

func TestAdminImportRefusals(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	raw := makeTarGz(t, tarFile{name: "a.md", body: "x"})
	_, err := e.importTar(t, "ghost", false, raw)
	wantCode(t, err, api.CodeNotFound)
	_, err = e.importTar(t, "Bad_Name", false, raw)
	wantCode(t, err, api.CodeBadRequest)
	_, err = (&api.AdminClient{BaseURL: e.adminBase, Token: tok("both")}).Import(ctx, "alpha", true, bytes.NewReader(raw))
	wantCode(t, err, api.CodeUnauthorized)
	// A non-empty space without force is refused before the upload is read,
	// even when the upload is large: the client gets the answer, not a
	// broken pipe.
	writeNote(t, e.client(tok("both"), "alpha"), "codex-mem/topic/a.md", "# A\n")
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "big.bin", Typeflag: tar.TypeReg, Mode: 0o644, Size: 64 << 20})
		chunk := make([]byte, 1<<20)
		for i := 0; i < 64; i++ {
			if _, err := tw.Write(chunk); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		tw.Close()
		gz.Close()
		pw.Close()
	}()
	_, err = e.admin.Import(ctx, "alpha", false, pr)
	pr.CloseWithError(errors.New("done"))
	wantCode(t, err, api.CodeConflict)
}

// Failure after the swap puts the old content back and the old space serves
// again, with its data and history.
func TestAdminImportFailureKeepsTheOldSpace(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshSpace(t, "fresh")
	if _, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "codex-mem/topic/keep.md", body: noteBody})); err != nil {
		t.Fatal(err)
	}
	headBefore := git(t, filepath.Join(e.root, "fresh"), "rev-parse", "HEAD")
	e.ctl.h.importHook = func() error { return errors.New("injected failure after the swap") }
	_, err := e.importTar(t, "fresh", true, makeTarGz(t, tarFile{name: "codex-mem/topic/new.md", body: "new"}))
	e.ctl.h.importHook = nil
	if err == nil || !strings.Contains(err.Error(), "unchanged") && !strings.Contains(err.Error(), "injected") {
		t.Fatalf("err = %v", err)
	}
	dir := filepath.Join(e.root, "fresh")
	if _, serr := os.Stat(filepath.Join(dir, "codex-mem", "topic", "new.md")); !os.IsNotExist(serr) {
		t.Error("the failed import's content is in the space")
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("history changed: %s -> %s", headBefore, got)
	}
	if r, serr := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "xylophone-import-words"}); serr != nil || len(r.Hits) != 1 {
		t.Fatalf("the old space does not serve: %+v %v", r, serr)
	}
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/still-writable.md", "# W\n")
	for _, pat := range []string{".fresh.import-*", ".fresh.replaced-*", ".fresh.import-failed-*"} {
		if m, _ := filepath.Glob(filepath.Join(e.root, pat)); len(m) > 0 {
			t.Errorf("%s left behind: %v", pat, m)
		}
	}
	if st := spaceStatus(t, e, "fresh"); !st.Ready {
		t.Errorf("status: %+v", st)
	}
	// And an import still works afterwards.
	if _, err := e.importTar(t, "fresh", true, makeTarGz(t, tarFile{name: "codex-mem/topic/ok.md", body: noteBody})); err != nil {
		t.Fatalf("import after a failed one: %v", err)
	}
}

// While one space is being swapped, the others keep serving every request.
func TestAdminImportDoesNotDisturbOtherSpaces(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshSpace(t, "fresh")
	alpha := e.client(tok("both"), "alpha")
	writeNote(t, alpha, "codex-mem/topic/a.md", "# A\n\nalpha-steady-words\n")

	e.ctl.h.importHook = func() error { time.Sleep(700 * time.Millisecond); return nil } // a wide window
	defer func() { e.ctl.h.importHook = nil }()
	var stop atomic.Bool
	var wg sync.WaitGroup
	var errs, ok, freshDuringSwap atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			if r, err := alpha.Search(ctx, api.SearchRequest{Query: "alpha-steady-words"}); err != nil || len(r.Hits) != 1 {
				errs.Add(1)
			} else {
				ok.Add(1)
			}
			if i%5 == 0 {
				empty := ""
				if _, err := alpha.Apply(ctx, api.ApplyRequest{Reason: "w", Ops: []api.Op{{Op: api.OpWrite, Path: fmt.Sprintf("codex-mem/topic/w%d.md", i%7), SHA256: &empty, Content: "---\nkind: topic\nsummary: s.\n---\nx\n"}}}); err != nil && !api.IsCode(err, api.CodeConflict) {
					errs.Add(1)
				}
			}
			if _, err := e.client(token, "fresh").Status(ctx); err != nil {
				freshDuringSwap.Add(1)
			}
		}
	}()
	if _, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "codex-mem/topic/imp.md", body: noteBody})); err != nil {
		t.Fatal(err)
	}
	stop.Store(true)
	wg.Wait()
	if errs.Load() > 0 || ok.Load() < 10 {
		t.Errorf("other space: %d errors, %d good reads while a space was being swapped", errs.Load(), ok.Load())
	}
	if freshDuringSwap.Load() == 0 {
		t.Error("the swapped space kept answering during the swap window (the test did not hit the window)")
	}
	if r, err := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "xylophone-import-words"}); err != nil || len(r.Hits) != 1 {
		t.Fatalf("the imported space does not serve afterwards: %+v %v", r, err)
	}
}

// A config without a spaces: list serves the vault directory itself as its
// only space; swapping that directory is not possible and says why.
func TestAdminImportRefusesTheLegacyVaultDirectorySpace(t *testing.T) {
	exp := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	e := startAdminConfig(t, "127.0.0.1:0", false, "callers:\n  - {name: a, token_sha256: "+auth.HashToken("tok")+"}\nadmins:\n  - {name: root, sha256: "+auth.HashToken(adminTok)+", expires: "+exp+"}\n")
	_, err := e.importTar(t, "default", true, makeTarGz(t, tarFile{name: "a.md", body: "x"}))
	wantCode(t, err, api.CodeBadRequest)
	if !strings.Contains(err.Error(), "spaces") {
		t.Errorf("the refusal does not explain: %v", err)
	}
}

// rootEntries is n "./" directory entries.
func rootEntries(n int) []tarFile {
	var out []tarFile
	for i := 0; i < n; i++ {
		out = append(out, tarFile{name: "./", typeflag: tar.TypeDir, mode: 0o755})
	}
	return out
}
