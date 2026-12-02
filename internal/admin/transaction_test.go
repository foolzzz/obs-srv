package admin

// The admin API and the local `obs-srv admin-key` command edit the same file
// and the same git repository, from two processes. Each change is one
// transaction under the config lock: edit, reload, history commit, rollback.
// These tests run the local command's transaction in a goroutine from inside
// the API's reload step, the point where a second process can arrive.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type txEnv struct {
	dir, cfgPath string
	cfg          *config.Config
	h            http.Handler
	hist         *History
	onReload     func() // runs once, inside the API's reload step
}

func newTxEnv(t *testing.T) *txEnv {
	t.Helper()
	e := &txEnv{dir: t.TempDir()}
	e.cfgPath = filepath.Join(e.dir, "config.yaml")
	exp := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	raw := fmt.Sprintf(`spaces:
  - {name: alpha}
users:
  - name: alice
    keys:
      - {name: k1, sha256: %s, spaces: [alpha]}
admins:
  - {name: root, sha256: %s, expires: %s}
  - {name: stolen, sha256: %s, expires: %s}
`, auth.HashToken("obs_alice"), auth.HashToken("obs_root"), exp, auth.HashToken("obs_stolen"), exp)
	if err := os.WriteFile(e.cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	base := &config.Config{VaultDir: t.TempDir(), ConfigFile: e.cfgPath, ScanInterval: time.Second, ExternalQuiet: time.Second}
	cfg, err := base.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	e.cfg = cfg
	e.hist = NewHistory(e.cfgPath)
	reg := auth.NewRegistry([]auth.Entry{{User: "admin", Key: "root", SHA256: auth.HashToken("obs_root")}})
	e.h = New(Deps{
		Config: cfg,
		Reload: func() error {
			if f := e.onReload; f != nil {
				e.onReload = nil
				f()
			}
			return nil
		},
		Admins:  func() *auth.Registry { return reg },
		History: e.hist,
	})
	return e
}

func (e *txEnv) post(path, body string) int {
	req := httptest.NewRequest("POST", "http://127.0.0.1:8081"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer obs_root")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code
}

// localRevoke is what `obs-srv admin-key revoke --name stolen` does.
func (e *txEnv) localRevoke() error {
	ctx := context.Background()
	_, err := e.cfg.TransactAdmins(func(a *[]config.Admin) error {
		next := (*a)[:0:0]
		for _, x := range *a {
			if x.Name != "stolen" {
				next = append(next, x)
			}
		}
		*a = next
		return nil
	}, config.Steps{
		Ensure: func() error { return e.hist.Ensure(ctx) },
		Record: func() error {
			_, err := e.hist.Record(ctx, LocalAuthor, "admin-key.revoke", "stolen", LocalAuthor)
			return err
		},
	})
	return err
}

func (e *txEnv) file(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A local revoke that arrives while an API change is in flight waits for the
// whole change, then applies on top of it: both are in the file and in the
// audit, each attributed to its own author.
func TestLocalChangeWaitsForAPIChange(t *testing.T) {
	e := newTxEnv(t)
	var wg sync.WaitGroup
	localDone := make(chan error, 1)
	e.onReload = func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			localDone <- e.localRevoke()
		}()
		select {
		case err := <-localDone:
			t.Errorf("the local revoke finished while the API change was still applying (err=%v)", err)
		case <-time.After(300 * time.Millisecond):
		}
	}
	if code := e.post(api.PathAdminUserAdd, `{"name":"bob"}`); code != 200 {
		t.Fatalf("user.add = %d", code)
	}
	wg.Wait()
	if err := <-localDone; err != nil {
		t.Fatalf("local revoke: %v", err)
	}
	raw := e.file(t)
	if strings.Contains(raw, "name: stolen") || !strings.Contains(raw, "name: bob") {
		t.Fatalf("both changes must be in the file:\n%s", raw)
	}
	entries, err := e.hist.Log(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	var gotAPI, gotLocal bool
	for _, en := range entries {
		gotAPI = gotAPI || (en.Op == "user.add" && en.Admin == "root")
		gotLocal = gotLocal || (en.Op == "admin-key.revoke" && en.Admin == LocalAuthor)
	}
	if !gotAPI || !gotLocal {
		t.Fatalf("audit lacks an entry (api=%v local=%v): %+v", gotAPI, gotLocal, entries)
	}
}

// When the API change fails (here: git cannot commit) and is rolled back, a
// local revoke waiting behind it is not clobbered by the rollback: the revoked
// admin key stays revoked.
func TestRollbackDoesNotUndoALocalRevoke(t *testing.T) {
	e := newTxEnv(t)
	ctx := context.Background()
	if err := e.hist.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(e.dir, ".git", "index.lock")
	localDone := make(chan error, 1)
	e.onReload = func() {
		if err := os.WriteFile(lock, nil, 0o644); err != nil { // the commit will fail
			t.Fatal(err)
		}
		go func() { localDone <- e.localRevoke() }()
	}
	if code := e.post(api.PathAdminUserAdd, `{"name":"bob"}`); code != http.StatusInternalServerError {
		t.Fatalf("user.add = %d, want 500 (the commit cannot succeed)", code)
	}
	_ = os.Remove(lock)
	if err := <-localDone; err != nil {
		t.Fatalf("local revoke: %v", err)
	}
	raw := e.file(t)
	if strings.Contains(raw, "name: stolen") {
		t.Fatalf("the revoked admin key is back:\n%s", raw)
	}
	if strings.Contains(raw, "name: bob") {
		t.Fatalf("the failed API change is still in the file:\n%s", raw)
	}
}

// A local command whose history commit fails exits with an error and leaves
// the file as it was, so "revoked" is never printed for an unrecorded change.
func TestLocalCommandFailsAndRestoresWhenHistoryFails(t *testing.T) {
	e := newTxEnv(t)
	ctx := context.Background()
	if err := e.hist.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	before := e.file(t)
	lock := filepath.Join(e.dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(lock)
	if err := e.localRevoke(); err == nil {
		t.Fatal("the local revoke reported success although its commit failed")
	}
	if e.file(t) != before {
		t.Errorf("the file was not restored:\n%s", e.file(t))
	}
}

func TestHistoryRepositoryIsPrivate(t *testing.T) {
	e := newTxEnv(t)
	if err := e.hist.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(e.dir, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Errorf(".git mode = %v: readable by others", st.Mode().Perm())
	}
}
