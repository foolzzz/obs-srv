package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// startVaultsAt is startVaults with a caller-chosen OBS_DATA_DIR.
func startVaultsAt(t *testing.T, root, yamlText string) *vaultsEnv {
	t.Helper()
	e := &vaultsEnv{root: root, ctl: &Control{}}
	e.cfgPath = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(e.cfgPath, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DataDir: root, Listen: ln.Addr().String(), Seed: e.cfgPath,
		ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunWith(ctx, cfg, "e2e", Options{
			Listener: ln, Control: e.ctl, ReloadInterval: time.Hour,
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	e.base = "http://" + ln.Addr().String()
	waitFor(t, 10*time.Second, "readyz", func() bool {
		resp, err := http.Get(e.base + api.PathReadyz)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	return e
}

const regressNote = "---\nkind: topic\nsummary: s.\n---\n# Secret\n\nonly-for-recipes-key\n"

// A vault may not be nested in a running one (nor hold the data directory
// with the catalog): the change is refused and nothing of it is served.
func TestNoVaultNestsInARunningOne(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	before := catalogState(t, e.root)
	for _, dir := range []string{filepath.Join(vaultDir(e.root, "alpha"), "recipes"), e.root, filepath.Join(e.root, "vaults")} {
		_, err := e.cat().AddVault(ctx, testAdmin, catalog.VaultInput{Name: "recipes", Dir: dir})
		if catalog.KindOf(err) != catalog.Invalid {
			t.Errorf("vault at %s: err = %v, want a refusal", dir, err)
		}
	}
	if catalogState(t, e.root) != before {
		t.Error("a refused vault changed the catalog")
	}
	vaults, err := e.cat().Load(ctx)
	if err != nil || len(vaults.Vaults) != 3 {
		t.Errorf("vaults = %+v %v", vaults, err)
	}
}

// A data directory that is a git work tree itself (an old single-vault
// layout): vaults default to <OBS_DATA_DIR>/vaults/<name>, inside that work
// tree. Each vault needs its own repo, or the server must refuse to start; it
// must not report ready and then fail every write.
func TestVaultInsideAnotherGitWorkTreeGetsItsOwnRepo(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	e := startVaultsAt(t, root, baseYAML())
	empty := ""
	if _, err := e.client("both", "alpha").Apply(context.Background(), api.ApplyRequest{Reason: "x", Ops: []api.Op{{
		Op: api.OpWrite, Path: "codex-mem/topic/w.md", SHA256: &empty, Content: regressNote,
	}}}); err != nil {
		t.Errorf("write to alpha: %v", err)
	}
	for _, sp := range []string{"alpha", "beta"} {
		if _, err := os.Stat(filepath.Join(vaultDir(root, sp), ".git")); err != nil {
			t.Errorf("vault %s has no repository of its own: %v", sp, err)
		}
	}
}

// Vault names must not be learnable without a key bound to them; the
// unauthenticated endpoints are the easiest place to learn them. (Spec §12
// and §5.3 currently ask for these labels and reasons: decide first.)
func TestUnauthenticatedEndpointsDoNotNameVaults(t *testing.T) {
	e := startVaults(t, baseYAML())
	for _, path := range []string{api.PathMetrics, api.PathReadyz, api.PathHealthz} {
		resp, err := http.Get(e.base + path) // no Authorization header
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		for _, name := range []string{"alpha", "beta"} {
			if strings.Contains(string(b), `"`+name+`"`) || strings.Contains(string(b), "vault "+name) {
				t.Errorf("unauthenticated %s (status %d) names vault %q", path, resp.StatusCode, name)
			}
		}
	}
}
