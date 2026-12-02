package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type vaultsEnv struct {
	root, cfgPath, base, metricsBase string
	ctl                              *Control
}

func tok(name string) string { return "tok-" + name }

func keyYAML(name string, vaults ...string) string {
	return fmt.Sprintf("{name: %s, sha256: %s, vaults: [%s]}", name, auth.HashToken(tok(name)), strings.Join(vaults, ", "))
}

// baseYAML is two vaults and a handful of keys covering every auth outcome.
func baseYAML() string {
	return `
vaults:
  - {name: alpha, description: "Alpha notes"}
  - {name: beta, description: "Beta notes"}
  - {name: default, description: "Default notes"}
users:
  - name: alice
    keys:
      - ` + keyYAML("both", "alpha", "beta") + `
      - ` + keyYAML("onlyalpha", "alpha") + `
      - {name: stale, sha256: ` + auth.HashToken(tok("stale")) + `, vaults: [alpha], expires: 2020-01-01}
  - name: bob
    keys:
      - ` + keyYAML("onlybeta", "beta") + `
  - name: gone
    disabled: true
    keys:
      - ` + keyYAML("offkey", "alpha") + `
callers:
  - {name: legacy, token_sha256: ` + auth.HashToken(tok("legacy")) + `}
`
}

func startVaults(t *testing.T, yamlText string) *vaultsEnv {
	t.Helper()
	return startVaultsEvery(t, yamlText, time.Hour) // reloads are triggered explicitly
}

func startVaultsEvery(t *testing.T, yamlText string, reloadEvery time.Duration) *vaultsEnv {
	t.Helper()
	e := &vaultsEnv{root: t.TempDir(), ctl: &Control{}}
	e.cfgPath = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(e.cfgPath, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.metricsBase = "http://" + mln.Addr().String()
	base := &config.Config{
		DataDir: e.root, Listen: ln.Addr().String(), ConfigFile: e.cfgPath,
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
			Listener: ln, MetricsListener: mln, Control: e.ctl, ReloadInterval: reloadEvery,
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run returned %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("Run did not stop after cancel")
		}
	})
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

func (e *vaultsEnv) client(key, vault string) *api.Client {
	return &api.Client{BaseURL: e.base, Token: tok(key), Vault: vault}
}

// setConfig rewrites the config file and reloads it now.
func (e *vaultsEnv) setConfig(t *testing.T, yamlText string) error {
	t.Helper()
	if err := os.WriteFile(e.cfgPath, []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	return e.ctl.Reload()
}

func (e *vaultsEnv) metrics(t *testing.T) string {
	t.Helper()
	resp, err := http.Get(e.metricsBase + api.PathMetrics)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func writeNote(t *testing.T, cl *api.Client, path, body string) {
	t.Helper()
	empty := ""
	_, err := cl.Apply(context.Background(), api.ApplyRequest{
		Reason: "add " + path,
		Ops:    []api.Op{{Op: api.OpWrite, Path: path, SHA256: &empty, Content: "---\nkind: topic\nsummary: test note.\n---\n" + body}},
	})
	if err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func vaultNames(g []api.VaultGrant) []string {
	out := []string{}
	for _, s := range g {
		out = append(out, s.Name)
	}
	return out
}

func TestVaultSelection(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	writeNote(t, e.client("both", "alpha"), "codex-mem/topic/note.md", "# Note\n\nzebra in alpha\n")
	writeNote(t, e.client("both", "beta"), "codex-mem/topic/note.md", "# Note\n\nzebra in beta\n")

	var unknownMsg, unboundMsg string
	tests := []struct {
		name    string
		key     string
		vault   string
		call    func(*api.Client) error
		wantErr api.ErrorCode // empty = success
		check   func(t *testing.T, err error)
	}{
		{name: "header on a bound vault", key: "both", vault: "beta",
			call: func(c *api.Client) error {
				st, err := c.Status(ctx)
				if err == nil && st.Vault != "beta" {
					return fmt.Errorf("status.vault = %q", st.Vault)
				}
				return err
			}},
		{name: "unknown vault", key: "both", vault: "nope", wantErr: api.CodeForbidden,
			call:  func(c *api.Client) error { _, err := c.Status(ctx); return err },
			check: func(t *testing.T, err error) { unknownMsg = api.AsError(err).Message }},
		{name: "unbound vault", key: "onlyalpha", vault: "beta", wantErr: api.CodeForbidden,
			call:  func(c *api.Client) error { _, err := c.Status(ctx); return err },
			check: func(t *testing.T, err error) { unboundMsg = api.AsError(err).Message }},
		{name: "malformed header", key: "both", vault: "Bad_Name", wantErr: api.CodeBadRequest,
			call: func(c *api.Client) error { _, err := c.Status(ctx); return err }},
		{name: "no header, one vault", key: "onlyalpha",
			call: func(c *api.Client) error {
				st, err := c.Status(ctx)
				if err == nil && st.Vault != "alpha" {
					return fmt.Errorf("status.vault = %q", st.Vault)
				}
				return err
			}},
		{name: "no header, several vaults, read", key: "both", wantErr: api.CodeVaultRequired,
			call: func(c *api.Client) error {
				_, err := c.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/note.md"}})
				return err
			},
			check: func(t *testing.T, err error) {
				raw, _ := json.Marshal(api.AsError(err).Details)
				var g []api.VaultGrant
				if json.Unmarshal(raw, &g) != nil || len(g) != 2 || g[0].Name != "alpha" || g[0].Description != "Alpha notes" || g[1].Name != "beta" {
					t.Errorf("details = %s", raw)
				}
			}},
		{name: "no header, several vaults, write", key: "both", wantErr: api.CodeVaultRequired,
			call: func(c *api.Client) error {
				_, err := c.Apply(ctx, api.ApplyRequest{Reason: "x", Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/topic/note.md", Text: "x"}}})
				return err
			}},
		{name: "no header, several vaults, search fans out", key: "both",
			call: func(c *api.Client) error {
				r, err := c.Search(ctx, api.SearchRequest{Query: "zebra"})
				if err == nil && (len(r.Hits) != 2 || r.Hits[0].Vault != "alpha" || r.Hits[1].Vault != "beta" || r.Total != 2) {
					return fmt.Errorf("hits = %+v total %d", r.Hits, r.Total)
				}
				return err
			}},
		{name: "no header, several vaults, grep fans out", key: "both",
			call: func(c *api.Client) error {
				r, err := c.Grep(ctx, api.GrepRequest{Pattern: "zebra"})
				if err == nil && (len(r.Matches) != 2 || r.Matches[0].Vault != "alpha" || r.Matches[1].Vault != "beta") {
					return fmt.Errorf("matches = %+v", r.Matches)
				}
				return err
			}},
		{name: "one vault still stamps search hits", key: "onlybeta",
			call: func(c *api.Client) error {
				r, err := c.Search(ctx, api.SearchRequest{Query: "zebra"})
				if err == nil && (len(r.Hits) != 1 || r.Hits[0].Vault != "beta") {
					return fmt.Errorf("hits = %+v", r.Hits)
				}
				return err
			}},
		{name: "header narrows a search to one vault", key: "both", vault: "alpha",
			call: func(c *api.Client) error {
				r, err := c.Search(ctx, api.SearchRequest{Query: "zebra"})
				if err == nil && (len(r.Hits) != 1 || r.Hits[0].Vault != "alpha") {
					return fmt.Errorf("hits = %+v", r.Hits)
				}
				return err
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(e.client(tc.key, tc.vault))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !api.IsCode(err, tc.wantErr) {
				t.Fatalf("err = %v, want code %s", err, tc.wantErr)
			}
			if tc.check != nil {
				tc.check(t, err)
			}
		})
	}
	if unknownMsg == "" || unknownMsg != unboundMsg {
		t.Errorf("unknown and unbound vaults must look identical: %q vs %q", unknownMsg, unboundMsg)
	}
}

func TestAuthOutcomes(t *testing.T) {
	e := startVaults(t, baseYAML())
	bodies := map[string]string{}
	for _, tc := range []struct{ name, token string }{
		{"unknown", "tok-nobody"}, {"expired", tok("stale")}, {"disabled", tok("offkey")}, {"missing", ""},
	} {
		req, _ := http.NewRequest(http.MethodGet, e.base+api.PathWhoami, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d", tc.name, resp.StatusCode)
		}
		bodies[tc.name] = string(b)
	}
	for name, b := range bodies {
		if b != bodies["unknown"] {
			t.Errorf("%s: body %q differs from the unknown-key body %q", name, b, bodies["unknown"])
		}
	}
	m := e.metrics(t)
	for _, want := range []string{
		`obs_auth_failures_total{reason="unknown"} 2`, `obs_auth_failures_total{reason="expired"} 1`, `obs_auth_failures_total{reason="disabled"} 1`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	// A legacy caller is a user and key of the same name bound to the vault "default" only.
	w, err := e.client("legacy", "").Whoami(context.Background())
	if err != nil || w.User != "legacy" || w.Key != "legacy" || !reflect.DeepEqual(vaultNames(w.Vaults), []string{"default"}) {
		t.Errorf("legacy whoami = %+v, %v", w, err)
	}
}

func TestWhoami(t *testing.T) {
	e := startVaults(t, baseYAML())
	w, err := e.client("both", "").Whoami(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if w.User != "alice" || w.Key != "both" || w.Expires != nil || len(w.Vaults) != 2 ||
		w.Vaults[0] != (api.VaultGrant{Name: "alpha", Description: "Alpha notes"}) || w.Vaults[1].Name != "beta" {
		t.Errorf("whoami = %+v", w)
	}
	w, err = e.client("onlybeta", "").Whoami(context.Background())
	if err != nil || !reflect.DeepEqual(vaultNames(w.Vaults), []string{"beta"}) {
		t.Errorf("onlybeta whoami = %+v, %v", w, err)
	}
}

func TestVaultIsolation(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	alpha := e.client("both", "alpha")
	beta := e.client("both", "beta")
	onlyBeta := e.client("onlybeta", "")
	const p = "codex-mem/topic/shared-path.md"

	writeNote(t, alpha, "codex-mem/topic/target.md", "# Target\n\nuniquealphaword\n")
	writeNote(t, alpha, "codex-mem/topic/linker.md", "# Linker\n\nSee [[target]] #alphatag\n")
	writeNote(t, alpha, p, "# Same\n\nfrom alpha\n")
	writeNote(t, beta, p, "# Same\n\nfrom beta\n")

	if r, err := onlyBeta.Search(ctx, api.SearchRequest{Query: "uniquealphaword"}); err != nil || len(r.Hits) != 0 {
		t.Errorf("search leaked: %+v, %v", r, err)
	}
	if _, err := onlyBeta.Read(ctx, api.ReadRequest{Paths: []string{"codex-mem/topic/target.md"}}); err == nil {
		t.Error("read of an alpha-only note succeeded in beta")
	}
	if r, err := onlyBeta.Backlinks(ctx, api.LinksRequest{Path: "codex-mem/topic/target.md"}); err == nil && len(r.Links) != 0 {
		t.Errorf("backlinks leaked: %+v", r)
	}
	if r, err := onlyBeta.Tags(ctx, api.TagsRequest{}); err != nil || strings.Contains(fmt.Sprint(r.Tags), "alphatag") {
		t.Errorf("tags leaked: %+v, %v", r, err)
	}
	if _, err := onlyBeta.History(ctx, api.HistoryRequest{Path: "codex-mem/topic/target.md"}); err == nil {
		t.Error("history of an alpha-only note is visible in beta")
	}
	// The key bound only to beta cannot reach alpha at all.
	if _, err := e.client("onlybeta", "alpha").Status(ctx); !api.IsCode(err, api.CodeForbidden) {
		t.Errorf("onlybeta -> alpha: %v", err)
	}

	// The same path holds independent notes.
	ra, err := alpha.Read(ctx, api.ReadRequest{Paths: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := beta.Read(ctx, api.ReadRequest{Paths: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ra.Results[0].Content, "from alpha") || !strings.Contains(rb.Results[0].Content, "from beta") || ra.Results[0].SHA256 == rb.Results[0].SHA256 {
		t.Errorf("same path leaked across vaults: %q vs %q", ra.Results[0].Content, rb.Results[0].Content)
	}
	// Editing one leaves the other alone.
	sha := ra.Results[0].SHA256
	if _, err := alpha.Apply(ctx, api.ApplyRequest{Reason: "edit", Ops: []api.Op{{Op: api.OpEdit, Path: p, SHA256: &sha, Old: "from alpha", New: "edited alpha"}}}); err != nil {
		t.Fatal(err)
	}
	rb2, _ := beta.Read(ctx, api.ReadRequest{Paths: []string{p}})
	if rb2.Results[0].SHA256 != rb.Results[0].SHA256 {
		t.Error("edit in alpha changed beta")
	}
	// Each vault has its own git repository.
	if _, err := os.Stat(filepath.Join(e.root, "alpha", ".git")); err != nil {
		t.Errorf("alpha repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "beta", ".git")); err != nil {
		t.Errorf("beta repo: %v", err)
	}
}

func TestFanOutMerge(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	alpha, beta := e.client("both", "alpha"), e.client("both", "beta")
	for _, n := range []string{"a1", "a2", "a3"} {
		writeNote(t, alpha, "codex-mem/topic/"+n+".md", "# "+n+"\n\nfanword "+n+"\n")
	}
	for _, n := range []string{"b1", "b2"} {
		writeNote(t, beta, "codex-mem/topic/"+n+".md", "# "+n+"\n\nfanword "+n+"\n")
	}
	all := e.client("both", "")
	r, err := all.Search(ctx, api.SearchRequest{Query: "fanword", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 5 || len(r.Hits) != 5 {
		t.Fatalf("total %d hits %d", r.Total, len(r.Hits))
	}
	for i := 1; i < len(r.Hits); i++ {
		a, b := r.Hits[i-1], r.Hits[i]
		ok := a.Score > b.Score || (a.Score == b.Score && (a.Vault < b.Vault || (a.Vault == b.Vault && a.Path <= b.Path)))
		if !ok {
			t.Errorf("hits out of order at %d: %+v then %+v", i, a, b)
		}
	}
	for _, h := range r.Hits {
		if h.Vault == "" {
			t.Errorf("hit without vault: %+v", h)
		}
	}
	// limit applies after merging; total stays the sum.
	r2, err := all.Search(ctx, api.SearchRequest{Query: "fanword", Limit: 2})
	if err != nil || len(r2.Hits) != 2 || r2.Total != 5 {
		t.Fatalf("limited: %+v, %v", r2, err)
	}
	if r2.Hits[0].Path != r.Hits[0].Path || r2.Hits[0].Vault != r.Hits[0].Vault || r2.Hits[1].Path != r.Hits[1].Path {
		t.Errorf("limited result is not a prefix of the merged result")
	}
	// grep merges in vault-name order and keeps its truncation semantics.
	g, err := all.Grep(ctx, api.GrepRequest{Pattern: "fanword", Limit: 100})
	if err != nil || len(g.Matches) != 5 || g.Truncated {
		t.Fatalf("grep: %+v, %v", g, err)
	}
	for i, m := range g.Matches {
		want := "alpha"
		if i >= 3 {
			want = "beta"
		}
		if m.Vault != want {
			t.Errorf("grep match %d in %q, want %q", i, m.Vault, want)
		}
	}
	g2, err := all.Grep(ctx, api.GrepRequest{Pattern: "fanword", Limit: 4})
	if err != nil || len(g2.Matches) != 4 || !g2.Truncated {
		t.Errorf("truncated grep: %+v, %v", g2, err)
	}
}

func gitAuthors(t *testing.T, dir string) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "log", "--format=%an <%ae>").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func TestGitAuthorAndHistoryKey(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	cl := e.client("both", "alpha")
	writeNote(t, cl, "codex-mem/topic/who.md", "# Who\n")
	if got := gitAuthors(t, filepath.Join(e.root, "alpha")); got[0] != "alice <both@obs-srv.local>" {
		t.Errorf("author = %q", got[0])
	}
	h, err := cl.History(ctx, api.HistoryRequest{Path: "codex-mem/topic/who.md"})
	if err != nil || len(h.Entries) == 0 || h.Entries[0].Author != "alice" || h.Entries[0].Key != "both" {
		t.Errorf("history = %+v, %v", h, err)
	}
	st, err := cl.Status(ctx)
	if err != nil || st.Caller != "alice" || st.Key != "both" || st.Vault != "alpha" {
		t.Errorf("status = %+v, %v", st, err)
	}
	// A legacy caller keeps its old author and email.
	writeNote(t, e.client("legacy", "default"), "codex-mem/topic/legacy.md", "# Legacy\n")
	if got := gitAuthors(t, filepath.Join(e.root, "default")); got[0] != "legacy <legacy@obs-srv.local>" {
		t.Errorf("legacy author = %q", got[0])
	}
}

func TestHotReload(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	writeNote(t, e.client("both", "alpha"), "codex-mem/topic/keep.md", "# Keep\n\nkeepword\n")

	// A new key works after a reload, and a revoked one stops working.
	withNew := strings.Replace(baseYAML(), "  - name: bob\n", "  - name: carol\n    keys:\n      - "+keyYAML("fresh", "alpha")+"\n  - name: bob\n", 1)
	if _, err := e.client("fresh", "").Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) {
		t.Fatalf("fresh key before reload: %v", err)
	}
	if err := e.setConfig(t, withNew); err != nil {
		t.Fatal(err)
	}
	if w, err := e.client("fresh", "").Whoami(ctx); err != nil || w.User != "carol" {
		t.Fatalf("fresh key after reload: %+v, %v", w, err)
	}
	revoked := strings.Replace(withNew, "      - "+keyYAML("fresh", "alpha")+"\n", "      - "+keyYAML("fresh2", "alpha")+"\n", 1)
	if err := e.setConfig(t, revoked); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client("fresh", "").Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) {
		t.Errorf("revoked key: %v", err)
	}

	// Rebinding and descriptions apply without a restart.
	rebound := strings.Replace(revoked, keyYAML("onlyalpha", "alpha"), keyYAML("onlyalpha", "alpha", "beta"), 1)
	rebound = strings.Replace(rebound, `description: "Alpha notes"`, `description: "Alpha, edited"`, 1)
	if err := e.setConfig(t, rebound); err != nil {
		t.Fatal(err)
	}
	w, err := e.client("onlyalpha", "").Whoami(ctx)
	if err != nil || !reflect.DeepEqual(vaultNames(w.Vaults), []string{"alpha", "beta"}) || w.Vaults[0].Description != "Alpha, edited" {
		t.Errorf("rebound whoami = %+v, %v", w, err)
	}

	// An invalid config leaves the running one in place.
	bad := strings.Replace(rebound, keyYAML("onlybeta", "beta"), keyYAML("onlybeta", "ghost"), 1)
	if err := e.setConfig(t, bad); err == nil || !strings.Contains(err.Error(), "unknown vault") {
		t.Fatalf("invalid config: err = %v", err)
	}
	if _, err := e.client("onlyalpha", "").Whoami(ctx); err != nil {
		t.Errorf("old config lost after an invalid reload: %v", err)
	}
	if m := e.metrics(t); !strings.Contains(m, `obs_config_reload_total{result="error"} 1`) || !strings.Contains(m, `obs_config_reload_total{result="ok"} 3`) {
		t.Errorf("reload metrics:\n%s", grepLines(m, "obs_config_reload"))
	}

	// A new vault is usable right away; its directory is created and initialised.
	withGamma := strings.Replace(rebound, "users:\n", "  - {name: gamma, description: \"Gamma notes\"}\nusers:\n", 1)
	withGamma = strings.Replace(withGamma, keyYAML("onlybeta", "beta"), keyYAML("onlybeta", "beta", "gamma"), 1)
	if err := e.setConfig(t, withGamma); err != nil {
		t.Fatal(err)
	}
	gamma := e.client("onlybeta", "gamma")
	writeNote(t, gamma, "codex-mem/topic/g.md", "# G\n\ngammaword\n")
	if r, err := gamma.Search(ctx, api.SearchRequest{Query: "gammaword"}); err != nil || len(r.Hits) != 1 || r.Hits[0].Vault != "gamma" {
		t.Errorf("gamma search: %+v, %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "gamma", ".git")); err != nil {
		t.Errorf("gamma repo: %v", err)
	}

	// A removed vault answers 403 and its data stays on disk.
	if err := e.setConfig(t, rebound); err != nil {
		t.Fatal(err)
	}
	if _, err := gamma.Status(ctx); !api.IsCode(err, api.CodeForbidden) {
		t.Errorf("removed vault: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "gamma", "codex-mem", "topic", "g.md")); err != nil {
		t.Errorf("data of the removed vault is gone: %v", err)
	}
	// Existing vaults were not disturbed by any of it.
	if r, err := e.client("both", "alpha").Search(ctx, api.SearchRequest{Query: "keepword"}); err != nil || len(r.Hits) != 1 {
		t.Errorf("alpha after reloads: %+v, %v", r, err)
	}
}

func TestReloadKeepsDirAndSpaces(t *testing.T) {
	e := startVaults(t, baseYAML())
	moved := strings.Replace(baseYAML(), `{name: alpha, description: "Alpha notes"}`, `{name: alpha, description: "Alpha notes", dir: `+filepath.Join(e.root, "elsewhere")+`}`, 1)
	if err := e.setConfig(t, moved); err != nil {
		t.Fatal(err)
	}
	// The change is not applied: alpha still serves its original directory.
	writeNote(t, e.client("onlyalpha", ""), "codex-mem/topic/n.md", "# N\n")
	if _, err := os.Stat(filepath.Join(e.root, "alpha", "codex-mem", "topic", "n.md")); err != nil {
		t.Errorf("write went elsewhere: %v", err)
	}
}

func TestConfigFilePolling(t *testing.T) {
	e := startVaultsEvery(t, baseYAML(), 50*time.Millisecond)
	ctx := context.Background()
	withNew := strings.Replace(baseYAML(), "  - name: bob\n", "  - name: carol\n    keys:\n      - "+keyYAML("polled", "alpha")+"\n  - name: bob\n", 1)
	if err := os.WriteFile(e.cfgPath, []byte(withNew), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the polled config to apply", func() bool {
		_, err := e.client("polled", "").Whoami(ctx)
		return err == nil
	})
	// Garbage is rejected once and the old config keeps serving.
	if err := os.WriteFile(e.cfgPath, []byte("users: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the bad config to be counted", func() bool {
		return strings.Contains(e.metrics(t), `obs_config_reload_total{result="error"} 1`)
	})
	if _, err := e.client("polled", "").Whoami(ctx); err != nil {
		t.Errorf("old config lost: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // the same bad content is not retried on every poll
	if m := e.metrics(t); !strings.Contains(m, `obs_config_reload_total{result="error"} 1`) {
		t.Errorf("bad config counted again:\n%s", grepLines(m, "obs_config_reload"))
	}
}

// Requests in flight while configs are swapped must not race; run with -race.
func TestReloadWhileServing(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	writeNote(t, e.client("both", "alpha"), "codex-mem/topic/r.md", "# R\n\nraceword\n")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		cl := e.client("both", "")
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = cl.Search(ctx, api.SearchRequest{Query: "raceword"})
				_, _ = e.client("onlyalpha", "").Status(ctx)
			}
		}
	}()
	for i := 0; i < 6; i++ {
		y := baseYAML()
		if i%2 == 0 {
			y = strings.Replace(y, `description: "Alpha notes"`, fmt.Sprintf(`description: "Alpha %d"`, i), 1)
		}
		if err := e.setConfig(t, y); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	<-done
}

func grepLines(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestMCPVaults(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	writeNote(t, e.client("both", "alpha"), "codex-mem/topic/m.md", "# M\n\nmcpword alpha\n")
	writeNote(t, e.client("both", "beta"), "codex-mem/topic/m.md", "# M\n\nmcpword beta\n")

	connect := func(key, header string) *mcp.ClientSession {
		t.Helper()
		rt := &headerTransport{token: tok(key), vault: header}
		sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: e.base + api.PathMCP, HTTPClient: &http.Client{Transport: rt},
		}, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { sess.Close() })
		return sess
	}
	call := func(sess *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}

	sess := connect("both", "")
	instr := sess.InitializeResult().Instructions
	for _, want := range []string{"alpha: Alpha notes", "beta: Beta notes"} {
		if !strings.Contains(instr, want) {
			t.Errorf("instructions lack %q:\n%s", want, instr)
		}
	}
	if only := connect("onlybeta", "").InitializeResult().Instructions; strings.Contains(only, "alpha") {
		t.Errorf("instructions of a beta-only key mention alpha:\n%s", only)
	}

	if out, isErr := call(sess, "obs_whoami", nil); isErr || !strings.Contains(out, `"both"`) || !strings.Contains(out, "Beta notes") {
		t.Errorf("whoami: %v %s", isErr, out)
	}
	// vault argument selects; without it a multi-vault key must choose for reads.
	if out, isErr := call(sess, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}, "vault": "beta"}); isErr || !strings.Contains(out, "mcpword beta") {
		t.Errorf("read beta: %v %s", isErr, out)
	}
	if out, isErr := call(sess, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}}); !isErr || !strings.Contains(out, "vault_required") {
		t.Errorf("read without vault: %v %s", isErr, out)
	}
	if out, isErr := call(sess, "obs_search", map[string]any{"query": "mcpword"}); isErr || !strings.Contains(out, `"alpha"`) || !strings.Contains(out, `"beta"`) {
		t.Errorf("fan-out search: %v %s", isErr, out)
	}
	if out, isErr := call(sess, "obs_status", map[string]any{"vault": "nope"}); !isErr || !strings.Contains(out, "forbidden") {
		t.Errorf("unknown vault: %v %s", isErr, out)
	}
	// The tool argument wins over the header.
	hs := connect("both", "alpha")
	if out, isErr := call(hs, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}}); isErr || !strings.Contains(out, "mcpword alpha") {
		t.Errorf("header default: %v %s", isErr, out)
	}
	if out, isErr := call(hs, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}, "vault": "beta"}); isErr || !strings.Contains(out, "mcpword beta") {
		t.Errorf("argument over header: %v %s", isErr, out)
	}

	// Rebinding takes effect on the next call of an open session.
	narrowed := strings.Replace(baseYAML(), keyYAML("both", "alpha", "beta"), keyYAML("both", "alpha"), 1)
	if err := e.setConfig(t, narrowed); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(sess, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}, "vault": "beta"}); !isErr || !strings.Contains(out, "forbidden") {
		t.Errorf("unbound after reload: %v %s", isErr, out)
	}
	// A revoked key fails on the next call of an open session.
	revoked := strings.Replace(narrowed, keyYAML("both", "alpha"), keyYAML("renamed", "alpha"), 1)
	if err := e.setConfig(t, revoked); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "obs_status", Arguments: map[string]any{}}); err == nil {
		t.Error("a revoked key kept working in an open MCP session")
	}
}

type headerTransport struct{ token, vault string }

func (h *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+h.token)
	if h.vault != "" {
		r.Header.Set(api.HeaderVault, h.vault)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestMetricsAndReadyzAreNotOnTheAPIPort(t *testing.T) {
	e := startVaults(t, baseYAML())
	resp, err := http.Get(e.base + api.PathMetrics)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("API port /metrics = %d, want 404", resp.StatusCode)
	}
	if m := e.metrics(t); !strings.Contains(m, "obs_srv_index_notes") {
		t.Error("metrics listener does not serve the metrics")
	}
}

func TestMCPCallsRecordTheirVault(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: e.base + api.PathMCP, HTTPClient: &http.Client{Transport: &headerTransport{token: tok("both")}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "obs_status", Arguments: map[string]any{"vault": "beta"}}); err != nil {
		t.Fatal(err)
	}
	// The request's metric is recorded after its response has been written,
	// so the scrape can run first: wait for it instead of reading once.
	var m string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if m = e.metrics(t); strings.Contains(m, `op="mcp",vault="beta"`) || time.Now().After(deadline) {
			break
		}
	}
	if !strings.Contains(m, `op="mcp",vault="beta"`) {
		t.Errorf("no mcp request counted for vault beta:\n%s", grepLines(m, "op=\"mcp\""))
	}
}

func TestFanOutSkipsVaultsWithoutTheSpace(t *testing.T) {
	yamlText := `
vaults:
  - {name: alpha}
  - name: beta
    spaces:
      - {name: only-beta, prefix: "ob/", git: true, write: allow, search_default: true}
      - {name: root, prefix: "", git: true, write: allow, search_default: true}
users:
  - name: alice
    keys:
      - ` + keyYAML("both", "alpha", "beta") + `
`
	e := startVaults(t, yamlText)
	ctx := context.Background()
	empty := ""
	if _, err := e.client("both", "beta").Apply(ctx, api.ApplyRequest{Reason: "x", Ops: []api.Op{{Op: api.OpWrite, Path: "ob/n.md", SHA256: &empty, Content: "spaceword\n"}}}); err != nil {
		t.Fatal(err)
	}
	all := e.client("both", "")
	r, err := all.Search(ctx, api.SearchRequest{Query: "spaceword", Spaces: []string{"only-beta"}})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].Vault != "beta" {
		t.Errorf("search: %+v, %v", r, err)
	}
	g, err := all.Grep(ctx, api.GrepRequest{Pattern: "spaceword", Spaces: []string{"only-beta"}})
	if err != nil || len(g.Matches) != 1 {
		t.Errorf("grep: %+v, %v", g, err)
	}
	if _, err := all.Search(ctx, api.SearchRequest{Query: "spaceword", Spaces: []string{"nowhere"}}); !api.IsCode(err, api.CodeBadRequest) {
		t.Errorf("a space no vault has: %v", err)
	}
}

// A reload that fails for a reason that may pass later (the new vault's
// directory cannot be created yet) is retried by the next poll.
func TestPollRetriesATransientApplyFailure(t *testing.T) {
	e := startVaultsEvery(t, baseYAML(), 50*time.Millisecond)
	blocker := filepath.Join(e.root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	y := strings.Replace(baseYAML(), "users:\n", "  - {name: gamma, dir: "+filepath.Join(blocker, "sub")+"}\nusers:\n", 1)
	y = strings.Replace(y, keyYAML("onlybeta", "beta"), keyYAML("onlybeta", "beta", "gamma"), 1)
	if err := os.WriteFile(e.cfgPath, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the first failed attempt", func() bool {
		return strings.Contains(e.metrics(t), `obs_config_reload_total{result="error"}`)
	})
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the retry to succeed", func() bool {
		_, err := e.client("onlybeta", "gamma").Status(context.Background())
		return err == nil
	})
}
