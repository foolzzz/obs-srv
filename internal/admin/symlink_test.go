package admin

// writeAtomic now follows
// a symlinked config file and replaces its target. The history still stages
// the configured path, which git records as a symlink (its link text), so a
// change through the admin API produces no commit and no audit entry.

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestSymlinkedConfigChangeIsAudited(t *testing.T) {
	dir := t.TempDir()
	exp := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	raw := fmt.Sprintf("spaces:\n  - {name: alpha}\nusers:\n  - name: alice\n    keys:\n      - {name: k1, sha256: %s, spaces: [alpha]}\nadmins:\n  - {name: root, sha256: %s, expires: %s}\n",
		auth.HashToken("obs_alice"), auth.HashToken("obs_root"), exp)
	if err := os.WriteFile(filepath.Join(dir, "real.yaml"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.Symlink("real.yaml", cfgPath); err != nil {
		t.Fatal(err)
	}
	base := &config.Config{VaultDir: t.TempDir(), ConfigFile: cfgPath, ScanInterval: time.Second, ExternalQuiet: time.Second}
	cfg, err := base.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	hist := NewHistory(cfgPath)
	reg := auth.NewRegistry([]auth.Entry{{User: "admin", Key: "root", SHA256: auth.HashToken("obs_root")}})
	h := New(Deps{Config: cfg, Reload: func() error { return nil }, Admins: func() *auth.Registry { return reg }, History: hist})
	req := httptest.NewRequest("POST", "http://127.0.0.1:8081"+api.PathAdminUserAdd, strings.NewReader(`{"name":"bob"}`))
	req.Header.Set("Authorization", "Bearer obs_root")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("user.add = %d %s", rec.Code, rec.Body)
	}
	if st, err := os.Lstat(cfgPath); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.yaml is no longer a symlink")
	}
	if b, _ := os.ReadFile(cfgPath); !strings.Contains(string(b), "name: bob") {
		t.Fatalf("change not written through the link")
	}
	entries, err := hist.Log(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		if en.Op == "user.add" {
			return
		}
	}
	t.Fatalf("a successful admin change has no audit entry (history tracks the link, not the file): %+v", entries)
}
