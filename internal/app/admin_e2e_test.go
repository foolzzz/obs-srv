package app

import (
	"bytes"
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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type adminEnv struct {
	root, cfgDir, cfgPath string
	base, adminBase       string
	metricsBase           string
	logs                  *syncBuf
	admin                 *api.AdminClient
	ctl                   *Control
}

const adminTok = "obs_test-admin-key"

func adminYAML(adminLines string) string {
	return baseYAML() + "\nadmins:\n" + adminLines
}

func adminEntry(name, token string, days int) string {
	return fmt.Sprintf("  - {name: %s, sha256: %s, expires: %s}\n", name, auth.HashToken(token), time.Now().UTC().AddDate(0, 0, days).Format("2006-01-02"))
}

func startAdmin(t *testing.T) *adminEnv { return startAdminWith(t, "127.0.0.1:0", false) }

// startAdminWith starts the server with its admin listener on listenAddr.
// allowPublished is OBS_ADMIN_ALLOW_PUBLISHED.
func startAdminWith(t *testing.T, listenAddr string, allowPublished bool) *adminEnv {
	return startAdminConfig(t, listenAddr, allowPublished, adminYAML(adminEntry("root", adminTok, 30)))
}

// startAdminConfig is startAdminWith with the config file's text given.
func startAdminConfig(t *testing.T, listenAddr string, allowPublished bool, configYAML string) *adminEnv {
	t.Helper()
	e := &adminEnv{root: t.TempDir(), logs: &syncBuf{}, ctl: &Control{}}
	e.cfgDir = filepath.Join(t.TempDir(), "cfg")
	if err := os.MkdirAll(e.cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.cfgPath = filepath.Join(e.cfgDir, "config.yaml")
	if err := os.WriteFile(e.cfgPath, []byte(configYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	aln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	mln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.metricsBase = "http://" + mln.Addr().String()
	base := &config.Config{
		VaultDir: e.root, Listen: ln.Addr().String(), AdminListen: aln.Addr().String(), AdminAllowPublished: allowPublished, ConfigFile: e.cfgPath,
		ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond,
		ImportMaxBytes: 1 << 20, ImportMaxFiles: 50,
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
			Listener: ln, AdminListener: aln, MetricsListener: mln, Control: e.ctl, ReloadInterval: time.Hour,
			Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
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
	e.adminBase = fmt.Sprintf("http://127.0.0.1:%d", aln.Addr().(*net.TCPAddr).Port)
	e.admin = &api.AdminClient{BaseURL: e.adminBase, Token: adminTok}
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

func (e *adminEnv) client(token, space string) *api.Client {
	return &api.Client{BaseURL: e.base, Token: token, Space: space}
}

func (e *adminEnv) file(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// gitIn runs git in the config directory.
func (e *adminEnv) gitIn(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", e.cfgDir, "-c", "safe.directory=*"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func wantCode(t *testing.T, err error, code api.ErrorCode) {
	t.Helper()
	if !api.IsCode(err, code) {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

func TestAdminListenMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8081", ":8081", "10.1.2.3:8081", "[::]:8081", "example.com:8081", "8081"} {
		t.Run(addr, func(t *testing.T) {
			cfg := &config.Config{VaultDir: t.TempDir(), AdminListen: addr, ScanInterval: time.Second, ExternalQuiet: time.Second}
			err := Run(context.Background(), cfg, "e2e")
			if err == nil || !strings.Contains(err.Error(), "OBS_ADMIN_LISTEN") {
				t.Fatalf("Run err = %v, want a refusal naming OBS_ADMIN_LISTEN", err)
			}
		})
	}
}

func TestAdminCredentialsAreSeparate(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()

	// Normal keys are refused on the admin listener, whatever their spaces.
	// (Two failures only: a third within a minute would trip the rate limit.)
	for _, k := range []string{"both", "legacy"} {
		_, err := (&api.AdminClient{BaseURL: e.adminBase, Token: tok(k)}).Spaces(ctx)
		wantCode(t, err, api.CodeUnauthorized)
	}
	// An admin key is an unknown key on the main listener.
	_, err := e.client(adminTok, "alpha").Status(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	_, err = e.client(adminTok, "").Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	if resp, err := http.Post(e.base+"/mcp", "application/json", strings.NewReader("{}")); err == nil {
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("mcp without key: %d", resp.StatusCode)
		}
	}
	// The admin key works on the admin listener.
	if _, err := e.admin.Spaces(ctx); err != nil {
		t.Fatalf("admin key refused: %v", err)
	}
	// The admin API has no way to read the main API's endpoints and vice versa.
	resp, err := http.Get(e.base + api.PathAdminSpaces)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 && resp.StatusCode != 404 {
		t.Errorf("admin path on the main listener: %d", resp.StatusCode)
	}
}

func TestAdminKeyExpiry(t *testing.T) {
	e := startAdmin(t)
	// A second admin key that already expired (written by hand).
	raw := e.file(t)
	raw = append(raw, []byte(fmt.Sprintf("  - {name: stale, sha256: %s, expires: 2020-01-01}\n", auth.HashToken("obs_stale")))...)
	if err := os.WriteFile(e.cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reloadNow(t, e); err != nil {
		t.Fatal(err)
	}
	_, err := (&api.AdminClient{BaseURL: e.adminBase, Token: "obs_stale"}).Spaces(context.Background())
	wantCode(t, err, api.CodeUnauthorized)
}

// reloadNow pokes the server like SIGHUP, through an admin no-op that reloads.
func reloadNow(t *testing.T, e *adminEnv) error {
	t.Helper()
	// A description update to the same value reloads the file as a side effect.
	_, err := e.admin.SpaceUpdate(context.Background(), api.AdminSpaceRequest{Name: "alpha", Description: "Alpha notes"})
	return err
}

// The admin interface does not check Host or Origin: where it listens (a
// loopback address, or a port published on the host's loopback) and the admin
// key are its protection.
func TestAdminDoesNotCheckHostOrOrigin(t *testing.T) {
	e := startAdmin(t)
	get := func(host, origin, key string) int {
		req, _ := http.NewRequest("GET", e.adminBase+api.PathAdminSpaces, nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, tc := range []struct{ host, origin string }{
		{"", ""}, {"localhost:8081", ""}, {"evil.example", ""}, {"admin.internal:6066", ""}, {"obs-srv", ""},
		{"", "http://localhost:8081"}, {"", "https://anywhere.example"},
	} {
		if got := get(tc.host, tc.origin, adminTok); got != 200 {
			t.Errorf("Host %q Origin %q with the admin key: status %d, want 200", tc.host, tc.origin, got)
		}
		if got := get(tc.host, tc.origin, ""); got != 401 { // the key still decides
			t.Errorf("Host %q Origin %q without a key: status %d, want 401", tc.host, tc.origin, got)
		}
	}
}

func TestAdminAuthRateLimit(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	bad := &api.AdminClient{BaseURL: e.adminBase, Token: "obs_wrong"}
	for i := 1; i <= 2; i++ {
		_, err := bad.Spaces(ctx)
		wantCode(t, err, api.CodeUnauthorized)
	}
	_, err := bad.Spaces(ctx) // third failure within a minute: blocked
	wantCode(t, err, api.CodeRateLimited)
	// While the address is blocked, wrong keys get 429 ...
	_, err = bad.Spaces(ctx)
	wantCode(t, err, api.CodeRateLimited)
	// ... a valid admin key always gets in ...
	if _, err := e.admin.Spaces(ctx); err != nil {
		t.Fatalf("a valid admin key was refused from a blocked address: %v", err)
	}
	if _, err := e.admin.Whoami(ctx); err != nil {
		t.Fatalf("whoami from a blocked address: %v", err)
	}
	// ... and a request without any credential is a plain 401, not 429.
	resp, err := http.Get(e.adminBase + api.PathAdminSpaces)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no credential from a blocked address: %d, want 401", resp.StatusCode)
	}
	m := fetch(t, e.metricsBase+api.PathMetrics)
	if !strings.Contains(m, "obs_admin_auth_failures_total 5") {
		t.Errorf("metrics lack 5 admin auth failures:\n%s", grepLines(m, "obs_admin"))
	}
	if !strings.Contains(m, `obs_admin_requests_total{op="space.list",result="rate_limited"}`) {
		t.Errorf("metrics lack rate_limited requests:\n%s", grepLines(m, "obs_admin"))
	}
}

func fetch(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestAdminChangesAreLive(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	a := e.admin

	// user add -> key add: usable at once, only on its spaces.
	if _, err := a.UserAdd(ctx, api.AdminUserRequest{Name: "carol"}); err != nil {
		t.Fatal(err)
	}
	k, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "carol", Name: "k1", Spaces: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(k.Token, auth.KeyPrefix) || len(k.Token) != len(auth.KeyPrefix)+43 {
		t.Fatalf("token %q has the wrong shape", k.Token)
	}
	who, err := e.client(k.Token, "").Whoami(ctx)
	if err != nil || who.User != "carol" || who.Key != "k1" || len(who.Spaces) != 1 || who.Spaces[0].Name != "alpha" {
		t.Fatalf("whoami = %+v err=%v", who, err)
	}
	writeNote(t, e.client(k.Token, ""), "codex-mem/topic/carol.md", "# Carol\n\nnarwhal\n")
	_, err = e.client(k.Token, "beta").Status(ctx)
	wantCode(t, err, api.CodeForbidden)

	// bind / unbind.
	if _, err := a.KeyBind(ctx, api.AdminKeyBindRequest{User: "carol", Name: "k1", Space: "beta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client(k.Token, "beta").Status(ctx); err != nil {
		t.Fatalf("after bind: %v", err)
	}
	_, err = a.KeyBind(ctx, api.AdminKeyBindRequest{User: "carol", Name: "k1", Space: "beta"})
	wantCode(t, err, api.CodeConflict)
	if _, err := a.KeyUnbind(ctx, api.AdminKeyBindRequest{User: "carol", Name: "k1", Space: "beta"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.client(k.Token, "beta").Status(ctx)
	wantCode(t, err, api.CodeForbidden)
	_, err = a.KeyUnbind(ctx, api.AdminKeyBindRequest{User: "carol", Name: "k1", Space: "alpha"})
	wantCode(t, err, api.CodeBadRequest) // would leave the key with no space
	_, err = a.KeyUnbind(ctx, api.AdminKeyBindRequest{User: "carol", Name: "k1", Space: "beta"})
	wantCode(t, err, api.CodeNotFound)

	// user disable -> its keys 401; enable -> back.
	if _, err := a.UserDisable(ctx, api.AdminUserRequest{Name: "carol"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.client(k.Token, "").Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	if _, err := a.UserEnable(ctx, api.AdminUserRequest{Name: "carol"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client(k.Token, "").Whoami(ctx); err != nil {
		t.Fatalf("after enable: %v", err)
	}

	// An existing user's keys are cut off the same way.
	_, err = a.UserDisable(ctx, api.AdminUserRequest{Name: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.client(tok("onlyalpha"), "").Status(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	if _, err := a.UserEnable(ctx, api.AdminUserRequest{Name: "alice"}); err != nil {
		t.Fatal(err)
	}

	// revoke -> 401.
	if _, err := a.KeyRevoke(ctx, api.AdminKeyRevokeRequest{User: "carol", Name: "k1"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.client(k.Token, "").Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	_, err = a.KeyRevoke(ctx, api.AdminKeyRevokeRequest{User: "carol", Name: "k1"})
	wantCode(t, err, api.CodeNotFound)

	// space add -> readable and writable by a bound key; update shows in whoami.
	sp, err := a.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "gamma", Description: "Gamma notes"})
	if err != nil {
		t.Fatal(err)
	}
	if sp.Dir != filepath.Join(e.root, "gamma") {
		t.Errorf("space dir = %s", sp.Dir)
	}
	if st, err := os.Stat(sp.Dir); err != nil || !st.IsDir() {
		t.Fatalf("space dir not created: %v", err)
	}
	k2, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "carol", Name: "k2", Spaces: []string{"gamma", "alpha"}, Expires: time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02")})
	if err != nil || k2.Expires == nil {
		t.Fatalf("key add: %+v %v", k2, err)
	}
	writeNote(t, e.client(k2.Token, "gamma"), "codex-mem/topic/g.md", "# G\n\nokapi\n")
	if r, err := e.client(k2.Token, "gamma").Search(context.Background(), api.SearchRequest{Query: "okapi"}); err != nil || len(r.Hits) != 1 {
		t.Fatalf("search in gamma: %+v %v", r, err)
	}
	if _, err := a.SpaceUpdate(ctx, api.AdminSpaceRequest{Name: "gamma", Description: "Gamma, renamed"}); err != nil {
		t.Fatal(err)
	}
	who, _ = e.client(k2.Token, "").Whoami(ctx)
	if len(who.Spaces) != 2 || who.Spaces[0].Name != "alpha" || who.Spaces[1].Description != "Gamma, renamed" {
		t.Errorf("whoami = %+v", who)
	}

	// space remove: refused while a key is bound, unless force.
	_, err = a.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Name: "gamma"})
	wantCode(t, err, api.CodeConflict)
	if !strings.Contains(err.Error(), "carol/k2") {
		t.Errorf("error does not name the bound key: %v", err)
	}
	if _, err := e.client(k2.Token, "gamma").Status(ctx); err != nil {
		t.Fatalf("a refused remove must change nothing: %v", err)
	}
	rm, err := a.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Name: "gamma", Force: true})
	if err != nil || len(rm.Unbound) != 1 || rm.Unbound[0] != "carol/k2" {
		t.Fatalf("force remove = %+v %v", rm, err)
	}
	_, err = e.client(k2.Token, "gamma").Status(ctx)
	wantCode(t, err, api.CodeForbidden)
	if _, err := os.Stat(filepath.Join(e.root, "gamma", "codex-mem", "topic", "g.md")); err != nil {
		t.Errorf("data of a removed space must stay on disk: %v", err)
	}
	if _, err := e.client(k2.Token, "alpha").Status(ctx); err != nil {
		t.Errorf("force unbind must keep the key's other spaces: %v", err)
	}
	// The last space cannot be removed; unknown ones are not found.
	_, err = a.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Name: "nope"})
	wantCode(t, err, api.CodeNotFound)

	// Listings.
	spaces, _ := a.Spaces(ctx)
	if got := len(spaces.Spaces); got != 3 {
		t.Errorf("spaces = %+v", spaces)
	}
	users, _ := a.Users(ctx)
	var legacy bool
	for _, u := range users.Users {
		legacy = legacy || (u.Name == "legacy" && u.Legacy)
	}
	if !legacy {
		t.Errorf("users = %+v lack the legacy caller", users)
	}
	_, err = a.UserDisable(ctx, api.AdminUserRequest{Name: "legacy"})
	wantCode(t, err, api.CodeBadRequest)
	_, err = a.UserDisable(ctx, api.AdminUserRequest{Name: "ghost"})
	wantCode(t, err, api.CodeNotFound)
	_, err = a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "ghost", Name: "x", Spaces: []string{"alpha"}})
	wantCode(t, err, api.CodeNotFound)
}

func TestAdminCannotSeeOrChangeAdmins(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	rootHash := auth.HashToken(adminTok)
	adminsSection := func() string {
		raw := string(e.file(t))
		i := strings.Index(raw, "admins:")
		if i < 0 {
			t.Fatalf("config lost its admins section:\n%s", raw)
		}
		return raw[i:]
	}
	before := adminsSection()

	// No endpoint lists or names admin keys or their hashes.
	var all strings.Builder
	for _, path := range []string{api.PathAdminSpaces, api.PathAdminUsers, api.PathAdminKeys, api.PathAdminAudit} {
		req, _ := http.NewRequest("GET", e.adminBase+path, nil)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		all.Write(b)
	}
	if s := all.String(); strings.Contains(s, rootHash) || strings.Contains(s, "root") || strings.Contains(s, adminTok) {
		t.Errorf("a listing leaks admin keys: %s", s)
	}

	// A user or key named like an admin key is just a user; nothing reaches admins.
	if _, err := e.admin.UserAdd(ctx, api.AdminUserRequest{Name: "root"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.admin.KeyAdd(ctx, api.AdminKeyAddRequest{User: "root", Name: "root", Spaces: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.admin.KeyRevoke(ctx, api.AdminKeyRevokeRequest{User: "root", Name: "root"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.admin.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "delta"}); err != nil {
		t.Fatal(err)
	}
	if after := adminsSection(); after != before {
		t.Errorf("admins section changed:\n--- before\n%s--- after\n%s", before, after)
	}
	// The admin key still works after all of that.
	if _, err := e.admin.Keys(ctx); err != nil {
		t.Fatal(err)
	}
	// There is no endpoint for admin keys at all.
	for _, path := range []string{"/admin/v1/admins", "/admin/v1/admin/add", "/admin/v1/admin-key/gen"} {
		req, _ := http.NewRequest("POST", e.adminBase+path, strings.NewReader(`{"name":"x"}`))
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("POST %s: %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestAdminInvalidChangeLeavesFileUntouched(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	a := e.admin
	if _, err := a.SpaceUpdate(ctx, api.AdminSpaceRequest{Name: "alpha", Description: "Alpha notes"}); err != nil { // creates the history
		t.Fatal(err)
	}
	before := e.file(t)
	headBefore := e.gitIn(t, "rev-parse", "HEAD")

	tests := []struct {
		name string
		call func() error
		code api.ErrorCode
	}{
		{"key on unknown space", func() error {
			_, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x", Spaces: []string{"nope"}})
			return err
		}, api.CodeBadRequest},
		{"duplicate key name", func() error {
			_, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "both", Spaces: []string{"alpha"}})
			return err
		}, api.CodeConflict},
		{"duplicate space", func() error {
			_, err := a.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "alpha"})
			return err
		}, api.CodeConflict},
		{"bad space name", func() error {
			_, err := a.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "Bad_Name"})
			return err
		}, api.CodeBadRequest},
		{"bad user name", func() error {
			_, err := a.UserAdd(ctx, api.AdminUserRequest{Name: "a b\nc"})
			return err
		}, api.CodeBadRequest},
		{"user clashes with a legacy caller", func() error {
			_, err := a.UserAdd(ctx, api.AdminUserRequest{Name: "legacy"})
			return err
		}, api.CodeConflict},
		{"expiry in the past", func() error {
			_, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x", Spaces: []string{"alpha"}, Expires: "2020-01-01"})
			return err
		}, api.CodeBadRequest},
		{"unparsable expiry", func() error {
			_, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x", Spaces: []string{"alpha"}, Expires: "soon"})
			return err
		}, api.CodeBadRequest},
		{"no spaces", func() error {
			_, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x"})
			return err
		}, api.CodeBadRequest},
		{"force remove would strand a key", func() error {
			// onlyalpha is bound to alpha only.
			_, err := a.SpaceRemove(ctx, api.AdminSpaceRemoveRequest{Name: "alpha", Force: true})
			return err
		}, api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, tc.call(), tc.code)
			if !bytes.Equal(e.file(t), before) {
				t.Fatalf("the config file changed:\n%s", e.file(t))
			}
		})
	}
	if head := e.gitIn(t, "rev-parse", "HEAD"); head != headBefore {
		t.Errorf("a refused change was committed")
	}
	// Strict JSON: unknown fields and trailing data are rejected.
	for _, body := range []string{`{"name":"zz","bogus":1}`, `{"name":"zz"} {"name":"yy"}`, `nope`} {
		req, _ := http.NewRequest("POST", e.adminBase+api.PathAdminUserAdd, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("body %q: status %d, want 400", body, resp.StatusCode)
		}
	}
	// Wrong method.
	resp, err := http.Post(e.adminBase+api.PathAdminSpaces, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 405 {
		t.Errorf("POST on a listing: %d", resp.StatusCode)
	}
	if !bytes.Equal(e.file(t), before) {
		t.Fatal("the config file changed")
	}
}

func TestAdminReloadFailureRestoresTheFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	e := startAdmin(t)
	ctx := context.Background()
	if _, err := e.admin.SpaceUpdate(ctx, api.AdminSpaceRequest{Name: "alpha", Description: "Alpha notes"}); err != nil {
		t.Fatal(err)
	}
	before := e.file(t)
	head := e.gitIn(t, "rev-parse", "HEAD")
	// The server cannot create the new space's directory.
	if err := os.Chmod(e.root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.root, 0o755) })
	_, err := e.admin.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "epsilon", Description: "never"})
	if err == nil {
		t.Fatal("space add succeeded although the directory cannot be created")
	}
	wantCode(t, err, api.CodeInternal)
	if !bytes.Equal(e.file(t), before) {
		t.Errorf("the config file was not restored:\n%s", e.file(t))
	}
	if got := e.gitIn(t, "rev-parse", "HEAD"); got != head {
		t.Error("a failed change was committed")
	}
	// The server still serves the old configuration.
	if _, err := e.client(tok("both"), "alpha").Status(ctx); err != nil {
		t.Errorf("old config no longer served: %v", err)
	}
	spaces, _ := e.admin.Spaces(ctx)
	if len(spaces.Spaces) != 3 {
		t.Errorf("spaces = %+v", spaces)
	}
}

func TestAdminAuditAndNoSecretsInLogsOrHistory(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	a := e.admin
	if _, err := a.UserAdd(ctx, api.AdminUserRequest{Name: "dave"}); err != nil {
		t.Fatal(err)
	}
	k, err := a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "dave", Name: "laptop", Spaces: []string{"alpha", "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.KeyUnbind(ctx, api.AdminKeyBindRequest{User: "dave", Name: "laptop", Space: "beta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.KeyRevoke(ctx, api.AdminKeyRevokeRequest{User: "dave", Name: "laptop"}); err != nil {
		t.Fatal(err)
	}
	// Failed attempts are not audited in history; they are only logged and counted.
	_, _ = a.KeyAdd(ctx, api.AdminKeyAddRequest{User: "dave", Name: "x", Spaces: []string{"nope"}})
	_, _ = (&api.AdminClient{BaseURL: e.adminBase, Token: "obs_wrong-token"}).Keys(ctx)

	got, err := a.Audit(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, en := range got.Entries {
		if en.Admin == "root" {
			ops = append(ops, en.Op+" "+en.Target)
			if en.Source != "127.0.0.1" || en.Commit == "" || time.Since(en.Time) > time.Minute {
				t.Errorf("entry = %+v", en)
			}
		}
	}
	want := []string{"key.revoke dave/laptop", "key.unbind dave/laptop:beta", "key.add dave/laptop", "user.add dave"} // newest first
	if strings.Join(ops, "|") != strings.Join(want, "|") {
		t.Errorf("audit ops = %v, want %v", ops, want)
	}
	if got.Entries[len(got.Entries)-1].Admin != "local" || got.Entries[len(got.Entries)-1].Op != "snapshot" {
		t.Errorf("first entry should be the snapshot of the initial file: %+v", got.Entries[len(got.Entries)-1])
	}
	if lim, _ := a.Audit(ctx, 2); len(lim.Entries) != 2 {
		t.Errorf("limit 2 returned %d entries", len(lim.Entries))
	}
	if _, err := a.Audit(ctx, -1); err != nil {
		t.Errorf("negative limit should fall back to the default: %v", err)
	}

	// Git: one commit per change, authored by the admin key, touching only the config file.
	log := e.gitIn(t, "log", "--format=%an|%ae|%s")
	for _, l := range []string{"root|root@obs-srv.local|key.add dave/laptop", "root|root@obs-srv.local|user.add dave", "local|local@obs-srv.local|snapshot config.yaml"} {
		if !strings.Contains(log, l) {
			t.Errorf("history lacks %q:\n%s", l, log)
		}
	}
	if files := strings.Fields(e.gitIn(t, "log", "--name-only", "--format=")); len(files) == 0 || strings.Count(strings.Join(files, " "), "config.yaml") != len(files) {
		t.Errorf("commits touch more than the config file: %v", files)
	}
	if st := e.gitIn(t, "status", "--porcelain"); strings.TrimSpace(st) != "" {
		t.Errorf("config dir is not clean:\n%s", st)
	}

	// Neither the new key nor its hash, nor the admin key, in logs, audit or commit messages.
	secrets := map[string]string{"new key": k.Token, "new key hash": auth.HashToken(k.Token), "admin key": adminTok, "wrong token": "obs_wrong-token"}
	auditJSON, _ := json.Marshal(got)
	haystacks := map[string]string{
		"server log": e.logs.String(), "audit": string(auditJSON),
		"commit messages": e.gitIn(t, "log", "--format=%B"),
		"commit history":  e.gitIn(t, "log", "-p", "--format=%B"),
	}
	for hn, h := range haystacks {
		for sn, s := range secrets {
			if strings.Contains(h, s) && !(hn == "commit history" && (sn == "new key hash")) {
				t.Errorf("%s contains the %s", hn, sn)
			}
		}
	}
	if !strings.Contains(e.logs.String(), `"admin request"`) || !strings.Contains(e.logs.String(), "admin authentication failed") {
		t.Errorf("admin requests are not logged:\n%s", e.logs.String())
	}

	m := fetch(t, e.metricsBase+api.PathMetrics)
	for _, want := range []string{
		`obs_admin_requests_total{op="key.add",result="ok"} 1`,
		`obs_admin_requests_total{op="key.add",result="bad_request"} 1`,
		`obs_admin_requests_total{op="key.list",result="unauthorized"} 1`,
		`obs_admin_auth_failures_total 1`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics lack %s:\n%s", want, grepLines(m, "obs_admin"))
		}
	}
}

func TestAdminKeyAddedLocallyIsLive(t *testing.T) {
	e := startAdmin(t)
	ctx := context.Background()
	cfg, err := (&config.Config{VaultDir: e.root, ConfigFile: e.cfgPath, ScanInterval: time.Second, ExternalQuiet: time.Second}).Parse(e.file(t))
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().AddDate(0, 0, 10).Format(time.RFC3339)
	if _, err := cfg.EditAdmins(func(a *[]config.Admin) error {
		*a = append(*a, config.Admin{Name: "second", SHA256: auth.HashToken("obs_second"), Expires: exp})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Written behind the server's back: the poll (here: any reload) picks it up.
	if _, err := (&api.AdminClient{BaseURL: e.adminBase, Token: "obs_second"}).Spaces(ctx); err == nil {
		t.Fatal("key worked before the server saw the file")
	}
	if err := reloadNow(t, e); err != nil {
		t.Fatal(err)
	}
	if _, err := (&api.AdminClient{BaseURL: e.adminBase, Token: "obs_second"}).Spaces(ctx); err != nil {
		t.Fatalf("new admin key refused after reload: %v", err)
	}
}
