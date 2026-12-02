package admin

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// At most two backups or archives run per vault; a third is refused with 429
// at once, and the slot is free again when one finishes.
func TestSnapshotsPerVaultAreLimited(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.md"), []byte("x"), 0o644)
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(2)
	var calls atomic.Int32
	h := New(Deps{
		Config: &config.Config{},
		Vault: func(name string) (VaultData, bool) {
			return VaultData{Dir: dir, WithLock: func(ctx context.Context, fn func() error) error {
				if calls.Add(1) <= 2 {
					started.Done()
				}
				<-release // the vault's write lock is busy
				return fn()
			}}, name == "alpha"
		},
	}).(*handler)
	req := func() *http.Request { return httptestRequest("/admin/v1/archive?vault=alpha") }
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := h.archive(context.Background(), req())
			if err == nil {
				resp.(*download).remove()
			}
			results <- err
		}()
	}
	started.Wait()
	_, err := h.archive(context.Background(), req())
	if !api.IsCode(err, api.CodeRateLimited) {
		t.Fatalf("a third concurrent archive: err = %v, want rate_limited", err)
	}
	// Another vault is not affected by it.
	if _, ok := h.acquire("beta"); !ok {
		t.Error("the limit is not per vault")
	}
	close(release)
	wg.Wait()
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Errorf("a running archive failed: %v", err)
		}
	}
	// Slots are free again, also after a refused or failed call.
	for i := 0; i < 3; i++ {
		resp, err := h.archive(context.Background(), req())
		if err != nil {
			t.Fatalf("archive %d after the others finished: %v", i, err)
		}
		resp.(*download).remove()
	}
}

func httptestRequest(target string) *http.Request {
	return httptest.NewRequest("GET", target, nil)
}

// A reader that stops reading is dropped after the write deadline and its
// snapshot directory is removed; it does not hold a slot or a file forever.
func TestStalledReaderIsDropped(t *testing.T) {
	old := writeStall
	writeStall = 400 * time.Millisecond
	defer func() { writeStall = old }()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dir := t.TempDir()
	big := make([]byte, 48<<20)
	rand.Read(big) // incompressible: the archive stays big
	os.WriteFile(filepath.Join(dir, "big.bin"), big, 0o644)
	exp := time.Now().Add(time.Hour)
	reg := auth.NewRegistry([]auth.Entry{{User: "admin", Key: "root", SHA256: auth.HashToken("obs_root"), Expires: &exp}})
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(cfgFile, []byte("vaults: []\n"), 0o600)
	h := New(Deps{
		Config: &config.Config{ConfigFile: cfgFile},
		Admins: func() *auth.Registry { return reg },
		Vault:  func(name string) (VaultData, bool) { return VaultData{Dir: dir}, name == "alpha" },
	}).(*handler)
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /admin/v1/archive?vault=alpha HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer obs_root\r\n\r\n")
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n') // the status line: the download has started
	if err != nil || line[:12] != "HTTP/1.1 200" {
		t.Fatalf("status line %q err %v", line, err)
	}
	// ... and now read nothing.
	deadline := time.Now().Add(15 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join(tmp, "obs-srv-snapshot-*"))
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stalled reader was not dropped; left: %v", left)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, ok := h.acquire("alpha"); !ok {
		t.Error("the dropped download still holds its slot")
	}
}

// Leftovers of an earlier run are swept at startup; recent ones (another
// server sharing the directory) and other files are left alone.
func TestSnapshotLeftoversAreSweptAtStartup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	oldDir := filepath.Join(tmp, "obs-srv-snapshot-old")
	newDir := filepath.Join(tmp, "obs-srv-snapshot-new")
	other := filepath.Join(tmp, "unrelated")
	oldFile := filepath.Join(tmp, "obs-srv-snapshot-123456") // the form an earlier version used
	for _, d := range []string{oldDir, newDir, other} {
		os.Mkdir(d, 0o700)
		os.WriteFile(filepath.Join(d, "data"), []byte("x"), 0o600)
	}
	os.WriteFile(oldFile, []byte("x"), 0o600)
	past := time.Now().Add(-2 * time.Hour)
	os.Chtimes(oldDir, past, past)
	os.Chtimes(oldFile, past, past)
	os.Chtimes(other, past, past)
	New(Deps{Config: &config.Config{}})
	for p, want := range map[string]bool{oldDir: false, oldFile: false, newDir: true, other: true} {
		_, err := os.Stat(p)
		if (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}
