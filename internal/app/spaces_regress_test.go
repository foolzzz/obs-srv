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

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// startSpacesAt is startSpaces with a caller-chosen OBS_VAULT_DIR.
func startSpacesAt(t *testing.T, root, yamlText string) *spacesEnv {
	t.Helper()
	e := &spacesEnv{root: root, ctl: &Control{}}
	e.cfgPath = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(e.cfgPath, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := &config.Config{
		VaultDir: root, Listen: ln.Addr().String(), ConfigFile: e.cfgPath,
		ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond,
	}
	raw, _ := os.ReadFile(e.cfgPath)
	cfg, err := base.Parse(raw)
	if err != nil {
		t.Fatal(err)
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

// A running single-vault deployment (no "spaces": default serves
// OBS_VAULT_DIR) hot-adds a spaces section. default keeps serving the volume
// root (a dir change needs a restart), so recipes at <root>/recipes would sit
// inside it. Either the reload is refused, or nothing of recipes may reach a
// key bound only to default.
func TestHotReloadNeverNestsANewSpaceInARunningOne(t *testing.T) {
	e := startSpaces(t, `
users:
  - name: alice
    keys:
      - `+keyYAML("dkey", "default")+`
`)
	ctx := context.Background()
	reloadErr := e.setConfig(t, `
spaces:
  - {name: default, description: general}
  - {name: recipes, description: recipes}
users:
  - name: alice
    keys:
      - `+keyYAML("dkey", "default")+`
  - name: chef
    keys:
      - `+keyYAML("rkey", "recipes")+`
`)
	if reloadErr != nil {
		// Refused: the old configuration must still be in effect.
		if _, err := e.client("rkey", "").Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) {
			t.Errorf("reload was refused but the new key works: %v", err)
		}
		return
	}
	// Accepted: recipes must work on its own and stay invisible to default.
	empty := ""
	if _, err := e.client("rkey", "").Apply(ctx, api.ApplyRequest{Reason: "x", Ops: []api.Op{{
		Op: api.OpWrite, Path: "codex-mem/topic/w.md", SHA256: &empty, Content: regressNote,
	}}}); err != nil {
		t.Errorf("write to recipes: %v", err)
	}
	dir := filepath.Join(e.root, "recipes", "codex-mem", "topic")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.md"), []byte(regressNote), 0o644); err != nil {
		t.Fatal(err)
	}
	dkey := e.client("dkey", "")
	deadline := time.Now().Add(2 * time.Second) // > several scan and external-commit cycles
	for time.Now().Before(deadline) {
		if r, err := dkey.Read(ctx, api.ReadRequest{Paths: []string{"recipes/codex-mem/topic/secret.md"}}); err == nil && len(r.Results) > 0 {
			t.Fatalf("a key bound only to default read a note of recipes:\n%s", r.Results[0].Content)
		}
		if g, err := dkey.Grep(ctx, api.GrepRequest{Pattern: "only-for-recipes-key", Zones: []string{"codex-mem", "root"}}); err == nil && len(g.Matches) > 0 {
			t.Fatalf("a key bound only to default grepped recipes: %+v", g.Matches)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if out, _ := exec.Command("git", "-C", e.root, "log", "--name-only", "--format=").CombinedOutput(); strings.Contains(string(out), "recipes/") {
		t.Errorf("default's git history holds recipes' files:\n%s", out)
	}
}

// Restart-based migration of a deployment whose OBS_VAULT_DIR is still the
// legacy single-vault repo: spaces default to <OBS_VAULT_DIR>/<name>, inside
// that work tree. Each space needs its own repo, or the server must refuse to
// start; it must not report ready and then fail every write.
func TestSpaceInsideAnotherGitWorkTreeGetsItsOwnRepo(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	e := startSpacesAt(t, root, baseYAML())
	empty := ""
	if _, err := e.client("both", "alpha").Apply(context.Background(), api.ApplyRequest{Reason: "x", Ops: []api.Op{{
		Op: api.OpWrite, Path: "codex-mem/topic/w.md", SHA256: &empty, Content: regressNote,
	}}}); err != nil {
		t.Errorf("write to alpha: %v", err)
	}
	for _, sp := range []string{"alpha", "beta"} {
		if _, err := os.Stat(filepath.Join(root, sp, ".git")); err != nil {
			t.Errorf("space %s has no repository of its own: %v", sp, err)
		}
	}
}

// Space names must not be learnable without a key bound to them; the
// unauthenticated endpoints are the easiest place to learn them. (Spec §12
// and §5.3 currently ask for these labels and reasons: decide first.)
func TestUnauthenticatedEndpointsDoNotNameSpaces(t *testing.T) {
	e := startSpaces(t, baseYAML())
	for _, path := range []string{api.PathMetrics, api.PathReadyz, api.PathHealthz} {
		resp, err := http.Get(e.base + path) // no Authorization header
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		for _, name := range []string{"alpha", "beta"} {
			if strings.Contains(string(b), `"`+name+`"`) || strings.Contains(string(b), "space "+name) {
				t.Errorf("unauthenticated %s (status %d) names space %q", path, resp.StatusCode, name)
			}
		}
	}
}
