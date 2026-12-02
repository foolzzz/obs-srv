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

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// vaultsEnv is a running server seeded from a YAML text. root is the data
// directory; vaults live in root/vaults/<name>.
type vaultsEnv struct {
	root, cfgPath, base, metricsBase string
	ctl                              *Control
}

// cat is the running server's catalog: changes through it apply at once.
func (e *vaultsEnv) cat() *catalog.Catalog { return e.ctl.Catalog() }

// admin is the actor of changes made in tests.
var testAdmin = catalog.Actor{Name: "test", Source: "127.0.0.1"}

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
	cfg := &config.Config{
		DataDir: e.root, Listen: ln.Addr().String(), Seed: e.cfgPath,
		ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond,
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
		w.Vaults[0].Name != "alpha" || w.Vaults[0].Description != "Alpha notes" || w.Vaults[1].Name != "beta" {
		t.Errorf("whoami = %+v", w)
	}
	// A seeded vault keeps the old built-in spaces, shown with their rules.
	var spaces []string
	for _, sp := range w.Vaults[0].Spaces {
		spaces = append(spaces, fmt.Sprintf("%s %s %s git=%v search=%v untrusted=%v", sp.Name, sp.Prefix, sp.Write, sp.Git, sp.Search, sp.Untrusted))
	}
	want := []string{
		"codex-mem codex-mem/ allow git=true search=true untrusted=false",
		"generated generated/ registered git=false search=false untrusted=false",
		"inbox inbox/ allow git=false search=false untrusted=true",
		"mine mine/ flag git=true search=true untrusted=false",
	}
	if !reflect.DeepEqual(spaces, want) {
		t.Errorf("spaces = %q, want %q", spaces, want)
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
	if _, err := os.Stat(filepath.Join(vaultDir(e.root, "alpha"), ".git")); err != nil {
		t.Errorf("alpha repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir(e.root, "beta"), ".git")); err != nil {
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
	if got := gitAuthors(t, vaultDir(e.root, "alpha")); got[0] != "alice <both@obs-srv.local>" {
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
	if got := gitAuthors(t, vaultDir(e.root, "default")); got[0] != "legacy <legacy@obs-srv.local>" {
		t.Errorf("legacy author = %q", got[0])
	}
}

// Every catalog change applies at once: keys, bindings, descriptions, vaults.
func TestCatalogChangesApplyLive(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	c := e.cat()
	writeNote(t, e.client("both", "alpha"), "codex-mem/topic/keep.md", "# Keep\n\nkeepword\n")

	// A new key works at once, and a revoked one stops working.
	if _, err := e.client("fresh", "").Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) {
		t.Fatalf("fresh key before it exists: %v", err)
	}
	if _, err := c.AddUser(ctx, testAdmin, "carol"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddKey(ctx, testAdmin, catalog.KeyInput{User: "carol", Name: "fresh", SHA256: auth.HashToken(tok("fresh")), Vaults: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	if w, err := e.client("fresh", "").Whoami(ctx); err != nil || w.User != "carol" {
		t.Fatalf("fresh key: %+v, %v", w, err)
	}
	if _, err := c.RevokeKey(ctx, testAdmin, "carol", "fresh"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client("fresh", "").Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) {
		t.Errorf("revoked key: %v", err)
	}

	// Rebinding and descriptions apply without a restart.
	if _, err := c.BindKey(ctx, testAdmin, "alice", "onlyalpha", "beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateVault(ctx, testAdmin, "alpha", "Alpha, edited"); err != nil {
		t.Fatal(err)
	}
	w, err := e.client("onlyalpha", "").Whoami(ctx)
	if err != nil || !reflect.DeepEqual(vaultNames(w.Vaults), []string{"alpha", "beta"}) || w.Vaults[0].Description != "Alpha, edited" {
		t.Errorf("rebound whoami = %+v, %v", w, err)
	}

	// A refused change leaves everything in place.
	if _, err := c.BindKey(ctx, testAdmin, "bob", "onlybeta", "ghost"); catalog.KindOf(err) != catalog.NotFound {
		t.Fatalf("bind to an unknown vault: err = %v", err)
	}
	if _, err := e.client("onlyalpha", "").Whoami(ctx); err != nil {
		t.Errorf("served state lost after a refused change: %v", err)
	}
	if m := e.metrics(t); !strings.Contains(m, `obs_catalog_changes_total{op="key.bind",result="not_found"} 1`) || !strings.Contains(m, `obs_catalog_changes_total{op="key.bind",result="ok"} 1`) {
		t.Errorf("change metrics:\n%s", grepLines(m, "obs_catalog"))
	}

	// A new vault is usable right away; its directory is created and initialised.
	if _, err := c.AddVault(ctx, testAdmin, catalog.VaultInput{Name: "gamma", Description: "Gamma notes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.BindKey(ctx, testAdmin, "bob", "onlybeta", "gamma"); err != nil {
		t.Fatal(err)
	}
	gamma := e.client("onlybeta", "gamma")
	writeNote(t, gamma, "topic/g.md", "# G\n\ngammaword\n")
	if r, err := gamma.Search(ctx, api.SearchRequest{Query: "gammaword"}); err != nil || len(r.Hits) != 1 || r.Hits[0].Vault != "gamma" {
		t.Errorf("gamma search: %+v, %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir(e.root, "gamma"), ".git")); err != nil {
		t.Errorf("gamma repo: %v", err)
	}

	// A removed vault answers 403 and its data stays on disk.
	if _, err := c.RemoveVault(ctx, testAdmin, "gamma", true); err != nil {
		t.Fatal(err)
	}
	if _, err := gamma.Status(ctx); !api.IsCode(err, api.CodeForbidden) {
		t.Errorf("removed vault: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir(e.root, "gamma"), "topic", "g.md")); err != nil {
		t.Errorf("data of the removed vault is gone: %v", err)
	}
	// Existing vaults were not disturbed by any of it.
	if r, err := e.client("both", "alpha").Search(ctx, api.SearchRequest{Query: "keepword"}); err != nil || len(r.Hits) != 1 {
		t.Errorf("alpha after the changes: %+v, %v", r, err)
	}
}

// A space change applies at once to its vault only: the vault is reindexed
// with the new rules, the others keep running untouched.
func TestSpaceChangesApplyLive(t *testing.T) {
	e := startVaults(t, baseYAML())
	ctx := context.Background()
	c := e.cat()
	alpha, beta := e.client("both", "alpha"), e.client("both", "beta")
	writeNote(t, alpha, "notes/a.md", "# A\n\nalphaword\n")
	writeNote(t, beta, "codex-mem/topic/b.md", "# B\n\nbetaword\n")
	betaBefore := e.ctl.h.hub.State().Vaults["beta"].API

	// A deny space over notes/: writes there are refused, reads still work.
	if _, err := c.AddSpace(ctx, testAdmin, "alpha", catalog.Space{Name: "notes", Prefix: "notes/", Write: catalog.WriteDeny, Git: true, SearchDefault: true, Description: "read only"}); err != nil {
		t.Fatal(err)
	}
	empty := ""
	_, err := alpha.Apply(ctx, api.ApplyRequest{Reason: "x", Ops: []api.Op{{Op: api.OpWrite, Path: "notes/b.md", SHA256: &empty, Content: "# B\n"}}})
	if !api.IsCode(err, api.CodeForbidden) {
		t.Fatalf("write into a deny space: %v", err)
	}
	if r, err := alpha.Search(ctx, api.SearchRequest{Query: "alphaword"}); err != nil || len(r.Hits) != 1 || r.Hits[0].Space != "notes" {
		t.Errorf("search after the space was added: %+v, %v", r, err)
	}
	// whoami shows the vault's spaces with their descriptions.
	w, _ := e.client("both", "").Whoami(ctx)
	var found bool
	for _, g := range w.Vaults {
		for _, sp := range g.Spaces {
			found = found || (g.Name == "alpha" && sp.Name == "notes" && sp.Description == "read only" && sp.Write == "deny")
		}
	}
	if !found {
		t.Errorf("whoami lacks the new space: %+v", w.Vaults)
	}
	// Allowing writes applies at once too.
	allow := catalog.WriteAllow
	if _, err := c.UpdateSpace(ctx, testAdmin, "alpha", "notes", catalog.SpacePatch{Write: &allow}); err != nil {
		t.Fatal(err)
	}
	writeNote(t, alpha, "notes/b.md", "# B\n")
	// Removing it: notes/ falls back to the vault's root again.
	if _, err := c.RemoveSpace(ctx, testAdmin, "alpha", "notes"); err != nil {
		t.Fatal(err)
	}
	if r, err := alpha.Search(ctx, api.SearchRequest{Query: "alphaword"}); err != nil || len(r.Hits) != 1 || r.Hits[0].Space != "root" {
		t.Errorf("search after the space was removed: %+v, %v", r, err)
	}
	// beta kept its service throughout.
	if e.ctl.h.hub.State().Vaults["beta"].API != betaBefore {
		t.Error("a space change in alpha restarted beta")
	}
	if r, err := beta.Search(ctx, api.SearchRequest{Query: "betaword"}); err != nil || len(r.Hits) != 1 {
		t.Errorf("beta: %+v, %v", r, err)
	}
}

// A local command changes the catalog from another process; the server's
// watcher applies it within its interval.
func TestCatalogWatchPicksUpLocalChanges(t *testing.T) {
	e := startVaultsEvery(t, baseYAML(), 50*time.Millisecond)
	ctx := context.Background()
	local := external(t, e.root, nil)
	if _, err := local.AddUser(ctx, catalogLocal, "carol"); err != nil {
		t.Fatal(err)
	}
	if _, err := local.AddKey(ctx, catalogLocal, catalog.KeyInput{User: "carol", Name: "polled", SHA256: auth.HashToken(tok("polled")), Vaults: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "the local change to apply", func() bool {
		_, err := e.client("polled", "").Whoami(ctx)
		return err == nil
	})
	if m := e.metrics(t); !strings.Contains(m, `obs_catalog_refresh_total{result="ok"}`) {
		t.Errorf("refresh metrics:\n%s", grepLines(m, "obs_catalog"))
	}
}

// Requests in flight while the served state is swapped (and alpha's runner
// replaced by a space change) must not race; run with -race.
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
		if _, err := e.cat().UpdateVault(ctx, testAdmin, "alpha", fmt.Sprintf("Alpha %d", i)); err != nil {
			t.Error(err)
		}
		if i%2 == 0 {
			if _, err := e.cat().AddSpace(ctx, testAdmin, "alpha", catalog.Space{Name: "s", Prefix: "s/", Git: true, SearchDefault: true}); err != nil {
				t.Error(err)
			}
		} else if _, err := e.cat().RemoveSpace(ctx, testAdmin, "alpha", "s"); err != nil {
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
	if _, err := e.cat().UnbindKey(ctx, testAdmin, "alice", "both", "beta"); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(sess, "obs_read", map[string]any{"paths": []string{"codex-mem/topic/m.md"}, "vault": "beta"}); !isErr || !strings.Contains(out, "forbidden") {
		t.Errorf("unbound after reload: %v %s", isErr, out)
	}
	// A revoked key fails on the next call of an open session.
	if _, err := e.cat().RevokeKey(ctx, testAdmin, "alice", "both"); err != nil {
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

// A local change the server cannot apply yet (the new vault's directory
// cannot be created) is retried by the watcher until it can.
func TestWatchRetriesATransientApplyFailure(t *testing.T) {
	e := startVaultsEvery(t, baseYAML(), 50*time.Millisecond)
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	local := external(t, e.root, nil)
	if _, err := local.AddVault(ctx, catalogLocal, catalog.VaultInput{Name: "gamma", Dir: filepath.Join(blocker, "sub")}); err != nil {
		t.Fatal(err)
	}
	if _, err := local.BindKey(ctx, catalogLocal, "bob", "onlybeta", "gamma"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the first failed attempt", func() bool {
		return strings.Contains(e.metrics(t), `obs_catalog_refresh_total{result="error"}`)
	})
	if _, err := e.client("onlybeta", "beta").Status(ctx); err != nil {
		t.Errorf("the served state was lost: %v", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the retry to succeed", func() bool {
		_, err := e.client("onlybeta", "gamma").Status(ctx)
		return err == nil
	})
}
