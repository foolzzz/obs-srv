package app

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// A legacy caller (callers:) is bound to the space "default" only. Adding a
// space through the admin interface must not silently grant it access, and the
// admin interface cannot unbind a legacy caller.
func TestSpaceAddDoesNotGrantLegacyCallers(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	if _, err := e.admin.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "private", Description: "only for bob"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.client(tok("legacy"), "private").Status(ctx)
	wantCode(t, err, api.CodeForbidden)
	if _, err := e.client(tok("legacy"), "default").Status(ctx); err != nil {
		t.Errorf("a legacy caller must keep its default space: %v", err)
	}
	keys, err := e.admin.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys.Keys {
		if k.Legacy && len(k.Spaces) != 1 {
			t.Errorf("legacy key %s is bound to %v", k.Name, k.Spaces)
		}
	}
}

// Requests that carry no credential at all do not count toward the admin rate
// limit: a web page reaching the loopback port through a port-forward, or any
// local process, must not be able to lock the real admin out.
func TestRequestsWithoutCredentialDoNotLockOutAdmin(t *testing.T) {
	e := startAdmin(t)
	for i := 0; i < 10; i++ {
		resp, err := http.Get(e.adminBase + api.PathAdminSpaces)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", resp.StatusCode)
		}
	}
	if _, err := e.admin.Spaces(context.Background()); err != nil {
		t.Fatalf("the admin was locked out by credential-less requests: %v", err)
	}
	// A wrong key still counts, and is the only thing that gets 429; the real
	// admin key keeps working while the address is blocked.
	bad := &api.AdminClient{BaseURL: e.adminBase, Token: "obs_wrong"}
	for i := 0; i < 3; i++ {
		_, _ = bad.Spaces(context.Background())
	}
	_, err := bad.Spaces(context.Background())
	wantCode(t, err, api.CodeRateLimited)
	if _, err := e.admin.Spaces(context.Background()); err != nil {
		t.Fatalf("the admin key was refused from a blocked address: %v", err)
	}
}

// "localhost" passes the address check by name; what it resolved to is what
// counts. A listener that is not on a loopback IP is refused.
func TestAdminListenerMustBeBoundToLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skipf("cannot listen on all interfaces: %v", err)
	}
	cfg := &config.Config{VaultDir: t.TempDir(), ScanInterval: time.Second, ExternalQuiet: time.Second}
	raw := []byte("callers:\n  - {name: a, token_sha256: " + hashA + "}\n")
	cfg, err = cfg.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	mainLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	err = RunWith(context.Background(), cfg, "e2e", Options{Listener: mainLn, AdminListener: ln})
	if err == nil {
		t.Fatal("an admin listener on 0.0.0.0 was accepted")
	}
}

const hashA = "0000000000000000000000000000000000000000000000000000000000000000"
