package app

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/pkg/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestKeyWriteScopeThroughRESTAndMCP(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	if _, err := e.ctl.Catalog().AddSpace(ctx, testAdmin, "alpha", catalog.Space{Name: "notes", Prefix: "notes/", Git: true, SearchDefault: true}); err != nil {
		t.Fatal(err)
	}
	scope := func(spaces *[]string) {
		t.Helper()
		if _, err := e.admin.KeyScope(ctx, api.AdminKeyScopeRequest{User: "alice", Name: "onlyalpha", Vault: "alpha", WriteSpaces: spaces}); err != nil {
			t.Fatal(err)
		}
	}
	notes := []string{"notes"}
	scope(&notes)

	cl := e.client(tok("onlyalpha"), "")
	rootWrite := func() error {
		empty := ""
		_, err := cl.Apply(ctx, api.ApplyRequest{Reason: "r", Ops: []api.Op{{Op: api.OpWrite, Path: "top.md", SHA256: &empty, Content: "x"}}})
		return err
	}

	// REST: root write refused with the allowed list, write inside succeeds.
	err := rootWrite()
	wantCode(t, err, api.CodeForbidden)
	if !strings.Contains(err.Error(), `this key may not write space "root"; it may write: notes`) {
		t.Errorf("message = %v", err)
	}
	writeNote(t, cl, "notes/in.md", "# In\n")
	// A key without a scope is unaffected.
	writeNote(t, e.client(tok("both"), "alpha"), "top2.md", "# Top\n")
	if m := fetch(t, e.metricsBase+api.PathMetrics); !strings.Contains(m, `reason="key_scope"`) {
		t.Errorf("no key_scope denial counted:\n%s", grepLines(m, "denied"))
	}

	// whoami over REST.
	who, err := cl.Whoami(ctx)
	if err != nil || len(who.Vaults) != 1 || who.Vaults[0].WriteSpaces == nil || len(*who.Vaults[0].WriteSpaces) != 1 || (*who.Vaults[0].WriteSpaces)[0] != "notes" {
		t.Fatalf("whoami = %+v, %v", who, err)
	}
	if who, _ := e.client(tok("both"), "alpha").Whoami(ctx); who.Vaults[0].WriteSpaces != nil {
		t.Errorf("an unrestricted key shows a scope: %+v", who.Vaults)
	}

	// MCP: an open session sees the same rules and later changes.
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: e.base + api.PathMCP, HTTPClient: &http.Client{Transport: &headerTransport{token: tok("onlyalpha")}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	apply := func(path string) (string, bool) {
		return call("obs_apply", map[string]any{"reason": "r", "ops": []map[string]any{{"op": "write", "path": path, "sha256": "", "content": "x"}}})
	}
	if out, isErr := call("obs_whoami", nil); isErr || !strings.Contains(out, `"write_spaces"`) || !strings.Contains(out, `"notes"`) {
		t.Errorf("mcp whoami: %v %s", isErr, out)
	}
	if out, isErr := apply("mcp-top.md"); !isErr || !strings.Contains(out, "may not write space") {
		t.Errorf("mcp root write: %v %s", isErr, out)
	}
	if out, isErr := apply("notes/mcp.md"); isErr {
		t.Errorf("mcp write inside the scope: %s", out)
	}

	// Changing the scope applies to the next request without a restart.
	scope(&[]string{}) // read-only
	if err := rootWrite(); !api.IsCode(err, api.CodeForbidden) {
		t.Errorf("REST write after read-only: %v", err)
	}
	if out, isErr := apply("notes/mcp2.md"); !isErr || !strings.Contains(out, "nothing (read-only)") {
		t.Errorf("open MCP session after read-only: %v %s", isErr, out)
	}
	scope(nil) // lift the limit
	if err := rootWrite(); err != nil {
		t.Errorf("REST write after lifting the limit: %v", err)
	}
	if out, isErr := apply("mcp-top2.md"); isErr {
		t.Errorf("open MCP session after lifting the limit: %s", out)
	}

	// The audit log records the changes.
	aud, err := e.admin.Audit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range aud.Entries {
		if a.Op == "key.scope" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("key.scope audit rows = %d, want 3", n)
	}
}
