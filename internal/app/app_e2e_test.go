package app

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const e2eToken = "e2e-token-alice"

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func gitLog(t *testing.T, dir string, n int) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "log", "-n", strconv.Itoa(n), "--format=%an|%s").Output()
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func startApp(t *testing.T) (dir, base, metricsBase string) {
	t.Helper()
	data := t.TempDir()
	// The seed's one vault, default, lives in <data>/vaults/default with the
	// old built-in spaces; the test vault is put there before the start.
	dir = vaultDir(data, "default")
	copyTree(t, "../../testdata/vault", dir)
	seed := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(seed, []byte("callers:\n  - {name: alice, token_sha256: "+auth.HashToken(e2eToken)+"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DataDir:       data,
		Seed:          seed,
		Listen:        ln.Addr().String(),
		ScanInterval:  50 * time.Millisecond,
		ExternalQuiet: 200 * time.Millisecond,
	}
	mln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunWith(ctx, cfg, "e2e", Options{Listener: ln, MetricsListener: mln, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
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
	base = "http://" + ln.Addr().String()
	waitFor(t, 10*time.Second, "readyz", func() bool {
		resp, err := http.Get(base + api.PathReadyz)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	return dir, base, "http://" + mln.Addr().String()
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestEndToEnd(t *testing.T) {
	dir, base, metricsBase := startApp(t)
	ctx := context.Background()
	cl := &api.Client{BaseURL: base, Token: e2eToken}
	const watering = "codex-mem/topic/watering.md"

	t.Run("status", func(t *testing.T) {
		st, err := cl.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Caller != "alice" || st.Version != "e2e" || st.Notes == 0 || st.HeadCommit == "" || st.ReadOnly {
			t.Errorf("status = %+v", st)
		}
	})

	t.Run("bad token", func(t *testing.T) {
		_, err := (&api.Client{BaseURL: base, Token: "nope"}).Status(ctx)
		if !api.IsCode(err, api.CodeUnauthorized) {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("search", func(t *testing.T) {
		resp, err := cl.Search(ctx, api.SearchRequest{Query: "watering"})
		if err != nil || len(resp.Hits) == 0 {
			t.Fatalf("search: %+v, %v", resp, err)
		}
		found := false
		for _, h := range resp.Hits {
			found = found || h.Path == watering
		}
		if !found {
			t.Errorf("%s not among hits", watering)
		}
	})

	var sha string
	t.Run("read edit read", func(t *testing.T) {
		r, err := cl.Read(ctx, api.ReadRequest{Paths: []string{watering}})
		if err != nil {
			t.Fatal(err)
		}
		sha = r.Results[0].SHA256
		if sha == "" || !strings.Contains(r.Results[0].Content, "Water deeply, not often.") {
			t.Fatalf("read: %+v", r.Results[0])
		}
		ap, err := cl.Apply(ctx, api.ApplyRequest{
			Reason: "tune watering advice",
			Ops:    []api.Op{{Op: api.OpEdit, Path: watering, SHA256: &sha, Old: "Water deeply, not often.", New: "Water deeply and rarely."}},
		})
		if err != nil || ap.Commit == "" {
			t.Fatalf("apply: %+v, %v", ap, err)
		}
		// The very next read must see the edit: apply rescans synchronously.
		r2, err := cl.Read(ctx, api.ReadRequest{Paths: []string{watering}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(r2.Results[0].Content, "Water deeply and rarely.") || r2.Results[0].SHA256 == sha {
			t.Errorf("edit not visible: %+v", r2.Results[0])
		}
		// Re-using the old hash is a conflict.
		_, err = cl.Apply(ctx, api.ApplyRequest{
			Reason: "stale",
			Ops:    []api.Op{{Op: api.OpEdit, Path: watering, SHA256: &sha, Old: "rarely", New: "often"}},
		})
		if !api.IsCode(err, api.CodeConflict) {
			t.Errorf("stale edit: %v", err)
		}
	})

	t.Run("backlinks and batch apply", func(t *testing.T) {
		before, err := cl.Backlinks(ctx, api.LinksRequest{Path: "[[soil]]"})
		if err != nil || len(before.Links) == 0 {
			t.Fatalf("backlinks: %+v, %v", before, err)
		}
		empty := ""
		ap, err := cl.Apply(ctx, api.ApplyRequest{
			Reason: "add mulch note",
			Ops: []api.Op{
				{Op: api.OpWrite, Path: "codex-mem/topic/mulch.md", SHA256: &empty,
					Content: "---\nkind: topic\nsummary: Mulch basics.\n---\n# Mulch\n\nSee [[soil]].\n"},
				{Op: api.OpAppend, Path: "codex-mem/topic/seeds.md", Text: "\nSee also [[mulch]].\n"},
			},
		})
		if err != nil || len(ap.Results) != 2 {
			t.Fatalf("batch: %+v, %v", ap, err)
		}
		after, err := cl.Backlinks(ctx, api.LinksRequest{Path: "[[soil]]"})
		if err != nil || len(after.Links) != len(before.Links)+1 {
			t.Errorf("backlinks %d -> %d (%v)", len(before.Links), len(after.Links), err)
		}
		_, err = cl.Apply(ctx, api.ApplyRequest{Reason: "x", Ops: []api.Op{{Op: api.OpAppend, Path: "mine/ideas.md", Text: "x"}}})
		if !api.IsCode(err, api.CodeForbidden) {
			t.Errorf("write to mine without flag: %v", err)
		}
	})

	t.Run("git history", func(t *testing.T) {
		log := gitLog(t, dir, 2)
		if !strings.HasPrefix(log[0], "alice|") || !strings.Contains(log[0], "add mulch note") ||
			!strings.HasPrefix(log[1], "alice|") || !strings.Contains(log[1], "tune watering advice") {
			t.Errorf("git log = %q", log)
		}
	})

	t.Run("mcp", func(t *testing.T) {
		c := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil)
		sess, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   base + api.PathMCP,
			HTTPClient: &http.Client{Transport: bearer{e2eToken}},
		}, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer sess.Close()
		for tool, want := range map[string]string{
			"obs_search": "codex-mem/topic/watering.md",
			"obs_status": "alice",
		} {
			args := map[string]any{}
			if tool == "obs_search" {
				args["query"] = "watering"
			}
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil || res.IsError {
				t.Fatalf("%s: %v %+v", tool, err, res)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, want) {
				t.Errorf("%s output lacks %q: %.200s", tool, want, text)
			}
		}
		// Unauthenticated MCP is rejected.
		_, err = mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil).Connect(ctx,
			&mcp.StreamableClientTransport{Endpoint: base + api.PathMCP}, nil)
		if err == nil {
			t.Error("connected to /mcp without a token")
		}
	})

	t.Run("external edit is committed by the external author", func(t *testing.T) {
		p := filepath.Join(dir, "codex-mem", "topic", "soil.md")
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("\nAdded outside the service.\n")
		f.Close()
		waitFor(t, 10*time.Second, "external commit", func() bool {
			return strings.HasPrefix(gitLog(t, dir, 1)[0], "external|")
		})
		resp, err := cl.Search(ctx, api.SearchRequest{Query: "outside the service"})
		if err != nil || len(resp.Hits) == 0 {
			t.Errorf("external edit not indexed: %+v, %v", resp, err)
		}
		lint, err := cl.Lint(ctx, api.LintRequest{})
		if err != nil || len(lint.ExternalCommits) == 0 {
			t.Errorf("lint external commits: %+v, %v", lint.ExternalCommits, err)
		}
	})

	t.Run("metrics", func(t *testing.T) {
		scrape := func() string {
			resp, err := http.Get(metricsBase + api.PathMetrics)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return string(b)
		}
		// The background loop bumps the external-commit counter after the
		// commit is already visible in git, so poll instead of reading once.
		wants := []string{"obs_srv_external_commits_total 1", `obs_srv_write_total{caller="alice",op="edit",result="ok"}`, "obs_srv_index_notes"}
		missing := func(body string) []string {
			var out []string
			for _, want := range wants {
				if !strings.Contains(body, want) {
					out = append(out, want)
				}
			}
			return out
		}
		body := scrape()
		for deadline := time.Now().Add(5 * time.Second); len(missing(body)) > 0 && time.Now().Before(deadline); {
			time.Sleep(25 * time.Millisecond)
			body = scrape()
		}
		for _, want := range missing(body) {
			t.Errorf("metrics lack %q", want)
		}
	})
}
