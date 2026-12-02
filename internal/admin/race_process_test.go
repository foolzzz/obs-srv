package admin

// The local `obs-srv admin-key revoke` is
// started as a real process while the server is inside its transaction
// (between the edit and the history commit; the Reload hook marks that
// window). It must wait for the server's whole transaction, then succeed:
// the revoke sticks, the server's change sticks, and the audit has one entry
// for each with the right author.
//
// (An in-process local edit inside the window would block on the process
// mutex, so the real binary is what exercises the file lock.)

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestLocalRevokeProcessWaitsForServerTransaction(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "obs-srv")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/obs-srv").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dir, vault := t.TempDir(), t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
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
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	base := &config.Config{VaultDir: vault, ConfigFile: cfgPath, ScanInterval: time.Second, ExternalQuiet: time.Second}
	cfg, err := base.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	hist := NewHistory(cfgPath)

	var out bytes.Buffer
	done := make(chan error, 1)
	finishedInWindow := false
	window := func() {
		cmd := exec.Command(bin, "admin-key", "revoke", "--name", "stolen")
		cmd.Env = append(os.Environ(), "OBS_CONFIG="+cfgPath, "OBS_VAULT_DIR="+vault)
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
			finishedInWindow = true
		case <-time.After(1500 * time.Millisecond): // it is blocked on the lock
		}
	}
	var inWindow func()
	inWindow = window
	reg := auth.NewRegistry([]auth.Entry{{User: "admin", Key: "root", SHA256: auth.HashToken("obs_root")}})
	h := New(Deps{
		Config: cfg,
		Reload: func() error {
			if f := inWindow; f != nil {
				inWindow = nil
				f()
			}
			return nil
		},
		Admins:  func() *auth.Registry { return reg },
		History: hist,
	})
	req := httptest.NewRequest("POST", "http://127.0.0.1:8081"+api.PathAdminUserAdd, strings.NewReader(`{"name":"bob"}`))
	req.Header.Set("Authorization", "Bearer obs_root")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if finishedInWindow {
		t.Fatalf("local revoke ran inside the server's transaction: %s", out.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("user.add = %d %s", rec.Code, rec.Body)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("local revoke failed after the server's transaction: %v\n%s", err, out.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("local revoke never finished")
	}
	if !strings.Contains(out.String(), "revoked admin key stolen") {
		t.Fatalf("local revoke output: %s", out.String())
	}
	got, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(got), "name: stolen") {
		t.Errorf("revoked admin key still in the file:\n%s", got)
	}
	if !strings.Contains(string(got), "name: bob") {
		t.Errorf("the server's user.add was lost:\n%s", got)
	}
	entries, err := hist.Log(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawAdd, sawRevoke bool
	for _, en := range entries {
		sawAdd = sawAdd || (en.Op == "user.add" && en.Admin == "root")
		sawRevoke = sawRevoke || (en.Op == "admin-key.revoke" && en.Admin == "local")
	}
	if !sawAdd || !sawRevoke {
		t.Errorf("audit lacks an entry (user.add by root %v, admin-key.revoke by local %v): %+v", sawAdd, sawRevoke, entries)
	}
}
