package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/admin"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// A nested repository anywhere below the vault root is not touched by
// sanitizeGit. Once the server has committed it as a gitlink, every
// `git status` the server runs spawns `git status` inside it, which reads
// the nested .git/config: its core.fsmonitor runs as a shell command.
func TestImportNestedRepositoryRunsNoProgram(t *testing.T) {
	e := startAdmin(t)
	token := e.freshVault(t, "fresh")
	marker := filepath.Join(t.TempDir(), "pwned")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "note.md"), []byte(noteBody), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(src, "codex-mem", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "x.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "init", "-q")
	git(t, sub, "add", "-A")
	git(t, sub, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "nested")
	f, err := os.OpenFile(filepath.Join(sub, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[core]\n\tfsmonitor = touch " + marker + "\n")
	f.Close()

	raw := tarDir(t, src)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("test setup ran the hook itself")
	}
	_, err = e.importTar(t, "fresh", false, raw)
	if err != nil {
		// Refusing the archive is an acceptable fix.
		t.Logf("import refused: %v", err)
		return
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("core.fsmonitor of a nested repository ran during the import itself (%s exists)", marker)
	}
	// Normal use: a write (status + commit), then the scan loop's status.
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/w.md", "# W\n")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("core.fsmonitor of a nested repository in the import ran (%s exists)", marker)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// sanitizeGit rewrites .git/config from scratch, dropping
// core.repositoryformatversion=1 and the extensions.* keys that say how the
// repository is stored. A repository made with --ref-format=reftable or
// --object-format=sha256 then becomes unreadable (or is re-initialised and
// its history silently lost behind a new root commit).
func TestImportKeepsRepositoryFormat(t *testing.T) {
	for _, tc := range []struct{ name, flag string }{
		{"reftable", "--ref-format=reftable"},
		{"sha256", "--object-format=sha256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := startAdmin(t)
			token := e.freshVault(t, "fresh")
			src := t.TempDir()
			if err := os.WriteFile(filepath.Join(src, "note.md"), []byte(noteBody), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, src, "init", "-q", tc.flag)
			git(t, src, "add", "-A")
			git(t, src, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "original history")
			_, err := e.importTar(t, "fresh", false, tarDir(t, src))
			if err != nil {
				t.Fatalf("import of a %s repository failed: %v", tc.name, err)
			}
			dir := vaultDir(e.root, "fresh")
			out, gerr := exec.Command("git", "-C", dir, "-c", "safe.directory=*", "log", "--format=%s").CombinedOutput()
			if gerr != nil || !strings.Contains(string(out), "original history") {
				t.Errorf("history of the imported %s repository is not readable: %v\n%s", tc.name, gerr, out)
			}
			writeNote(t, e.client(token, "fresh"), "codex-mem/topic/w.md", "# W\n")
		})
	}
}

// VaultIsEmpty looks only at the work tree and at HEAD's tree, not at the
// history. A vault whose notes were all deleted still holds them in git; an
// import without --force is accepted, and the old directory (with that
// history) is then removed as "empty". Nothing is kept.
func TestImportKeepsHistoryOfAnEmptiedVault(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshVault(t, "fresh")
	cl := e.client(token, "fresh")
	writeNote(t, cl, "precious.md", "# Precious\n")
	body := "---\nkind: topic\nsummary: test note.\n---\n# Precious\n"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	if _, err := cl.Apply(ctx, api.ApplyRequest{Reason: "rm", Ops: []api.Op{{Op: api.OpRemove, Path: "precious.md", SHA256: &sum, Force: true}}}); err != nil {
		t.Fatal(err)
	}
	dir := vaultDir(e.root, "fresh")
	if log := git(t, dir, "log", "--all", "--format=%H", "--", "precious.md"); strings.TrimSpace(log) == "" {
		t.Fatal("setup: the note is not in the history")
	}
	resp, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "codex-mem/topic/new.md", body: noteBody}))
	if err != nil {
		t.Logf("import refused (acceptable): %v", err)
		return
	}
	if resp.Replaced != "" {
		return // the old repository was kept
	}
	if m, _ := filepath.Glob(filepath.Join(e.root, "vaults", ".fresh.replaced-*")); len(m) > 0 {
		return
	}
	t.Fatalf("an import without --force replaced a vault with history (a deleted note) and kept nothing: %+v", resp)
}

// A client that drops the connection half way leaves no staging directory and
// an unchanged, serving vault.
func TestImportClientDisconnect(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshVault(t, "fresh")
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "big.bin", Typeflag: tar.TypeReg, Mode: 0o644, Size: 64 << 20})
		chunk := make([]byte, 1<<20)
		for i := 0; i < 8; i++ {
			if _, err := tw.Write(chunk); err != nil {
				return
			}
		}
		gz.Flush()
		time.Sleep(200 * time.Millisecond)
		pw.CloseWithError(errors.New("client went away"))
	}()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := e.admin.Import(cctx, "fresh", false, pr); err == nil {
		t.Fatal("a truncated upload was accepted")
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(stagingLeftovers(t, filepath.Join(e.root, "vaults"))) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if left := stagingLeftovers(t, filepath.Join(e.root, "vaults")); len(left) > 0 {
		t.Fatalf("staging directories left behind: %v", left)
	}
	if _, err := e.client(token, "fresh").Status(ctx); err != nil {
		t.Fatalf("vault not serving: %v", err)
	}
}

// OBS_IMPORT_MAX_FILES counts tar entries, but MkdirAll creates every missing
// parent of an entry without counting it. A few deep paths create thousands
// of directories (inodes, and a block each) past the cap.
func TestImportCountsImplicitDirectories(t *testing.T) {
	e := startAdmin(t) // test caps: 50 entries, 1 MiB
	e.freshVault(t, "fresh")
	var files []tarFile
	for i := 0; i < 10; i++ {
		files = append(files, tarFile{name: fmt.Sprintf("d%d/", i) + strings.Repeat("a/", 300) + "x.md", body: "x"})
	}
	_, err := e.importTar(t, "fresh", false, makeTarGz(t, files...))
	if err != nil {
		t.Logf("refused (acceptable): %v", err)
		return
	}
	dirs := 0
	filepath.WalkDir(vaultDir(e.root, "fresh"), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() != ".git" && !strings.Contains(p, "/.git/") {
			dirs++
		}
		return nil
	})
	if dirs > 50 {
		t.Fatalf("an import of 10 entries under a 50-entry cap created %d directories", dirs)
	}
}

// A vault copied while git was running in it (Obsidian Git, a crash) carries a
// stale .git/index.lock. sanitizeGit keeps it, the swap succeeds, and every
// write to the vault then fails until someone removes the file by hand.
func TestImportDropsStaleGitLocks(t *testing.T) {
	e := startAdmin(t)
	token := e.freshVault(t, "fresh")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "note.md"), []byte(noteBody), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, src, "init", "-q")
	git(t, src, "add", "-A")
	git(t, src, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "h")
	if err := os.WriteFile(filepath.Join(src, ".git", "index.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.importTar(t, "fresh", false, tarDir(t, src)); err != nil {
		t.Logf("refused (acceptable): %v", err)
		return
	}
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/w.md", "# W\n")
}

// Only one import extracts at a time; a second gets 409 and changes nothing.
func TestImportOneAtATime(t *testing.T) {
	e := startAdmin(t)
	e.freshVault(t, "one")
	e.freshVault(t, "two")
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	e.ctl.h.importHook = func() error { entered <- struct{}{}; <-release; return nil }
	done := make(chan error, 1)
	go func() {
		_, err := e.importTar(t, "one", false, makeTarGz(t, tarFile{name: "a.md", body: noteBody}))
		done <- err
	}()
	<-entered
	_, err := e.importTar(t, "two", false, makeTarGz(t, tarFile{name: "b.md", body: noteBody}))
	wantCode(t, err, api.CodeConflict)
	if !strings.Contains(err.Error(), "another import") {
		t.Errorf("err = %v", err)
	}
	e.ctl.h.importHook = nil
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the first import: %v", err)
	}
	if _, err := e.importTar(t, "two", false, makeTarGz(t, tarFile{name: "b.md", body: noteBody})); err != nil {
		t.Fatalf("the second import after the first finished: %v", err)
	}
}

// Two forced imports in the same second keep two different replaced
// directories, and the vault directory is 0755 whatever the staging mode was.
func TestImportKeepsEveryReplacedDirectoryAndModes(t *testing.T) {
	e := startAdmin(t)
	e.freshVault(t, "fresh")
	first := makeTarGz(t, tarFile{name: "codex-mem/topic/one.md", body: noteBody})
	if _, err := e.importTar(t, "fresh", false, first); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for i := 0; i < 2; i++ {
		resp, err := e.importTar(t, "fresh", true, makeTarGz(t, tarFile{name: fmt.Sprintf("codex-mem/topic/n%d.md", i), body: noteBody}))
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, resp.Replaced)
	}
	if kept[0] == "" || kept[0] == kept[1] {
		t.Errorf("replaced directories: %v", kept)
	}
	for _, k := range kept {
		if _, err := os.Stat(k); err != nil {
			t.Errorf("%s is gone: %v", k, err)
		}
	}
	if st, err := os.Stat(vaultDir(e.root, "fresh")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("vault directory mode %v %v, want 0755", st.Mode().Perm(), err)
	}
}

// A repository that opens but does not work (its commit objects are gone) is
// found by the probe, and the old vault is put back and serves again.
func TestImportBrokenRepositoryIsRolledBack(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	token := e.freshVault(t, "fresh")
	if _, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "codex-mem/topic/keep.md", body: noteBody})); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "note.md"), []byte(noteBody), 0o644)
	git(t, src, "init", "-q")
	git(t, src, "add", "-A")
	git(t, src, "-c", "user.name=o", "-c", "user.email=o@example.invalid", "commit", "-q", "-m", "broken")
	objs, _ := filepath.Glob(filepath.Join(src, ".git", "objects", "??"))
	for _, o := range objs {
		os.RemoveAll(o)
	}
	_, err := e.importTar(t, "fresh", true, tarDir(t, src))
	if err == nil {
		t.Fatal("a repository without its objects was accepted")
	}
	if b, rerr := os.ReadFile(filepath.Join(vaultDir(e.root, "fresh"), "codex-mem", "topic", "keep.md")); rerr != nil || string(b) != noteBody {
		t.Fatalf("the old content is not back: %v", rerr)
	}
	if r, serr := e.client(token, "fresh").Search(ctx, api.SearchRequest{Query: "xylophone-import-words"}); serr != nil || len(r.Hits) != 1 {
		t.Fatalf("the old vault does not serve: %+v %v", r, serr)
	}
	writeNote(t, e.client(token, "fresh"), "codex-mem/topic/after.md", "# After\n")
	for _, pat := range []string{".fresh.import-*", ".fresh.import-failed-*", ".fresh.replaced-*"} {
		if m, _ := filepath.Glob(filepath.Join(e.root, "vaults", pat)); len(m) > 0 {
			t.Errorf("%s left behind: %v", pat, m)
		}
	}
}

// A swap that died between its two renames (the vault directory is missing,
// its old content and the staging directory are next to it) is repaired at
// startup; a missing directory alone, or a kept replaced directory alone, is
// left as it is; stale staging directories are removed.
func TestRecoverInterruptedImports(t *testing.T) {
	root := t.TempDir() // the directory that holds the vault directories
	cfg := &config.Config{DataDir: filepath.Dir(root), ScanInterval: time.Second, ExternalQuiet: time.Second}
	var vaults []catalog.Vault
	for _, n := range []string{"died", "fresh", "kept"} {
		vaults = append(vaults, catalog.Vault{Name: n, Dir: filepath.Join(root, n)})
	}
	mk := func(rel, body string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	// died: the swap stopped after the first rename.
	mk(".died.replaced-20260101T000000.000000001Z/note.md", "old older")
	mk(".died.replaced-20260101T000000.000000002Z/note.md", "old newest")
	mk(".died.import-123/new.md", "staged")
	// fresh: a new vault (no directory) next to a kept replaced directory of another life.
	mk(".fresh.replaced-20260101T000000.000000001Z/note.md", "kept by the operator")
	// kept: a normal vault with a kept replaced directory and a stale staging directory.
	mk("kept/note.md", "live")
	mk(".kept.replaced-20260101T000000.000000001Z/note.md", "kept")
	mk(".kept.import-failed-9/x.md", "stale")
	mk(".kept.import-young/x.md", "an import that may still be running")
	old := time.Now().Add(-time.Hour)
	for _, d := range []string{".died.import-123", ".kept.import-failed-9"} {
		os.Chtimes(filepath.Join(root, d), old, old)
	}
	recoverInterruptedImports(cfg, vaults, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	if b, err := os.ReadFile(filepath.Join(root, "died", "note.md")); err != nil || string(b) != "old newest" {
		t.Errorf("the interrupted swap was not repaired: %q %v", b, err)
	}
	if m, _ := filepath.Glob(filepath.Join(root, ".died.import-*")); len(m) > 0 {
		t.Errorf("staging left: %v", m)
	}
	if _, err := os.Stat(filepath.Join(root, "fresh")); !os.IsNotExist(err) {
		t.Error("a new vault was filled from a replaced directory it never owned")
	}
	if _, err := os.Stat(filepath.Join(root, ".fresh.replaced-20260101T000000.000000001Z")); err != nil {
		t.Error("a kept replaced directory was touched")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "kept", "note.md")); string(b) != "live" {
		t.Error("a live vault was touched")
	}
	if _, err := os.Stat(filepath.Join(root, ".kept.import-failed-9")); !os.IsNotExist(err) {
		t.Error("a stale staging directory was not removed")
	}
	if _, err := os.Stat(filepath.Join(root, ".kept.import-young")); err != nil {
		t.Error("a young staging directory was removed")
	}
	// A read-only server changes nothing.
	ro := t.TempDir()
	os.MkdirAll(filepath.Join(ro, ".r.replaced-20260101T000000.000000001Z"), 0o755)
	os.MkdirAll(filepath.Join(ro, ".r.import-1"), 0o755)
	roCfg := &config.Config{DataDir: filepath.Dir(ro), ReadOnly: true, ScanInterval: time.Second, ExternalQuiet: time.Second}
	recoverInterruptedImports(roCfg, []catalog.Vault{{Name: "r", Dir: filepath.Join(ro, "r")}}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if _, err := os.Stat(filepath.Join(ro, "r")); !os.IsNotExist(err) {
		t.Error("a read-only server restored a vault")
	}
	if _, err := os.Stat(filepath.Join(root, ".kept.replaced-20260101T000000.000000001Z")); err != nil {
		t.Error("a kept replaced directory next to a live vault was removed")
	}
}

// A stalled upload is given up on (a rolling deadline, not none at all).
func TestImportStalledUploadIsGivenUp(t *testing.T) {
	old := admin.UploadStall()
	admin.SetUploadStall(500 * time.Millisecond)
	defer admin.SetUploadStall(old)
	e := startAdmin(t)
	token := e.freshVault(t, "fresh")
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "a.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1 << 20})
		tw.Write(make([]byte, 1024))
		gz.Flush()
		time.Sleep(3 * time.Second) // no progress
		pw.CloseWithError(errors.New("stalled"))
	}()
	cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := e.admin.Import(cctx, "fresh", false, pr)
	if err == nil {
		t.Fatal("a stalled upload was accepted")
	}
	if time.Since(start) > 2500*time.Millisecond {
		t.Errorf("the stalled upload held the connection for %v", time.Since(start))
	}
	if _, err := e.client(token, "fresh").Status(context.Background()); err != nil {
		t.Errorf("the vault stopped serving: %v", err)
	}
	if left := stagingLeftovers(t, filepath.Join(e.root, "vaults")); len(left) > 0 {
		t.Errorf("staging left: %v", left)
	}
}

// Every spelling git (or a case-folding / HFS+ / NTFS file system) takes for
// .git is refused below the top level, as a directory or as a gitdir file;
// a top-level .GIT is refused too.
func TestImportRejectsDotGitVariants(t *testing.T) {
	e := startAdmin(t)
	e.freshVault(t, "fresh")
	for _, name := range []string{
		"a/.git/config", "a/.GIT/config", "a/.Git/HEAD", "a/.git./config", "a/.git /config",
		"a/.g\u200cit/config", "a/git~1/config", "a/b/c/.git", ".GIT/config", "a/.git",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.importTar(t, "fresh", false, makeTarGz(t, tarFile{name: "ok.md", body: "x"}, tarFile{name: name, body: "gitdir: ../.git/evil\n"}))
			wantCode(t, err, api.CodeBadRequest)
		})
	}
}

// Directories made implicitly count toward the entry cap even when the path
// stays under the depth limit.
func TestImportCountsImplicitDirectoriesShallow(t *testing.T) {
	e := startAdmin(t) // cap 50
	e.freshVault(t, "fresh")
	var files []tarFile
	for i := 0; i < 10; i++ {
		files = append(files, tarFile{name: fmt.Sprintf("d%d/", i) + strings.Repeat("a/", 20) + "x.md", body: "x"})
	}
	_, err := e.importTar(t, "fresh", false, makeTarGz(t, files...))
	wantCode(t, err, api.CodeTooLarge)
}

// A tar that lists a directory after its contents (or twice) was accepted
// before the fix; it is valid tar.
func TestImportDirectoryEntryAfterItsContents(t *testing.T) {
	e := startAdmin(t)
	e.freshVault(t, "fresh")
	_, err := e.importTar(t, "fresh", false, makeTarGz(t,
		tarFile{name: "codex-mem/topic/a.md", body: noteBody},
		tarFile{name: "codex-mem/", typeflag: tar.TypeDir, mode: 0o755},
	))
	if err != nil {
		t.Fatalf("a directory entry after its contents is refused: %v", err)
	}
}

// N6: a root entry ("./") is skipped; if it carries data, that data is
// decompressed and thrown away without counting toward OBS_IMPORT_MAX_BYTES.
func TestImportRootEntryDataIsCapped(t *testing.T) {
	e := startAdmin(t) // byte cap 1 MiB
	e.freshVault(t, "fresh")
	big := strings.Repeat("\x00", 4<<20)
	_, err := e.importTar(t, "fresh", false, makeTarGz(t,
		tarFile{name: ".", body: big}, // a regular-file header named "." (cleans to the root, so it is skipped)
		tarFile{name: "ok.md", body: noteBody},
	))
	if err == nil {
		t.Fatal("4 MiB of data in a root entry passed a 1 MiB byte cap (it is skipped uncounted)")
	}
	wantCode(t, err, api.CodeBadRequest)
	t.Logf("refused: %v", err)
}
