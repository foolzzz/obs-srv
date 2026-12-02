package admin

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
)

func backupTestHandler(t *testing.T, dir string) *handler {
	t.Helper()
	return New(Deps{
		Config: &config.Config{},
		Space: func(name string) (SpaceData, bool) {
			return SpaceData{Dir: dir}, name == "alpha"
		},
	}).(*handler)
}

func tarNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = true
	}
}

// A space whose directory is a symbolic link (a hand-written `dir:`, or
// OBS_VAULT_DIR pointing at a link in the single-space layout) must archive
// the files of the directory the link points at. WalkDir does not follow a
// symlinked root, so the archive comes back empty and the call succeeds.
func TestArchiveOfSymlinkedSpaceDir(t *testing.T) {
	real := t.TempDir()
	if err := os.MkdirAll(filepath.Join(real, "codex-mem"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "codex-mem", "a.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "space")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	h := backupTestHandler(t, link)
	req := httptest.NewRequest("GET", "/admin/v1/archive?space=alpha", nil)
	resp, err := h.archive(context.Background(), req)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	d := resp.(*download)
	defer d.remove()
	names := tarNames(t, d.path)
	if !names["codex-mem/a.md"] {
		t.Fatalf("the archive of a space whose directory is a symlink lacks its files; entries: %v", names)
	}
}

// A client that goes away while the bundle is being produced must not leave
// files in the temp directory, and must not kill `git bundle create` half way
// (it would leave <snapshot>.lock behind): the snapshot runs to its end under a
// context of its own, in a private directory that is removed with the download.
func TestCancelledBackupLeavesNoTempFiles(t *testing.T) {
	repo := t.TempDir()
	snap := filepath.Join(t.TempDir(), "snaptmp")
	if err := os.Mkdir(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	big := make([]byte, 64<<20) // incompressible, so pack-objects takes a while
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "big.bin")
	git("commit", "-q", "-m", "big")

	t.Setenv("TMPDIR", snap)
	h := backupTestHandler(t, repo)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	resp, err := h.backup(ctx, httptest.NewRequest("GET", "/admin/v1/backup?space=alpha", nil))
	t.Logf("backup returned after %v: %v", time.Since(start), err)
	if err == nil {
		// The snapshot is not tied to the client; whoever would have sent the
		// file removes it, as sendDownload does when the client is gone.
		resp.(*download).remove()
	}
	time.Sleep(2 * time.Second) // let an orphaned pack-objects finish
	left, _ := os.ReadDir(snap)
	for _, e := range left {
		fi, _ := e.Info()
		t.Errorf("left in the temp directory after a cancelled backup: %s (%d bytes)", e.Name(), fi.Size())
	}
}

// The snapshot is a private copy of the space; it must stay 0600 while it
// waits in the temp directory. CreateTemp makes it 0600, but `git bundle
// create` writes <file>.lock with 0666&^umask and renames it over the file.
func TestBundleSnapshotIsPrivate(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	h := backupTestHandler(t, repo)
	resp, err := h.backup(context.Background(), httptest.NewRequest("GET", "/admin/v1/backup?space=alpha", nil))
	if err != nil {
		t.Fatal(err)
	}
	d := resp.(*download)
	defer d.remove()
	fi, err := os.Stat(d.path)
	if err != nil {
		t.Fatal(err)
	}
	if m := fi.Mode().Perm(); m != 0o600 {
		t.Errorf("bundle snapshot %s has mode %o, want 600", d.path, m)
	}
}
