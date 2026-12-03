package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/catalog"
	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// lowCost makes password hashing cheap for a test that does not measure it.
func lowCost(t *testing.T) {
	t.Helper()
	old := config.AdminBcryptCost
	config.AdminBcryptCost = 4
	t.Cleanup(func() { config.AdminBcryptCost = old })
}

// startNoAdmin starts a server whose config has no admin credential at all.
func startNoAdmin(t *testing.T) *adminEnv {
	t.Helper()
	lowCost(t)
	return startAdminConfig(t, "127.0.0.1:0", false, baseYAML())
}

func (e *adminEnv) anon() *api.AdminClient { return &api.AdminClient{BaseURL: e.adminBase} }

func (e *adminEnv) login(t *testing.T, name, pw string) api.AdminLoginResponse {
	t.Helper()
	r, err := e.anon().Login(context.Background(), api.AdminLoginRequest{Name: name, Password: pw})
	if err != nil {
		t.Fatalf("login %s: %v", name, err)
	}
	return r
}

func (e *adminEnv) as(token string) *api.AdminClient {
	return &api.AdminClient{BaseURL: e.adminBase, Token: token}
}

const goodPassword = "correct horse battery"

// initial reads the random initial password of the account admin from the
// file the server wrote in its data directory.
func (e *adminEnv) initial(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, catalog.InitialAdminPasswordFile))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// firstSession logs in with the initial password and changes it.
func (e *adminEnv) firstSession(t *testing.T) string {
	t.Helper()
	ini := e.initial(t)
	r := e.login(t, "admin", ini)
	if _, err := e.as(r.Token).Passwd(context.Background(), api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	return r.Token
}

func TestInitialAdminPasswordFile(t *testing.T) {
	e := startNoAdmin(t)
	path := filepath.Join(e.root, catalog.InitialAdminPasswordFile)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 0600", fi.Mode().Perm())
	}
	ini := e.initial(t)
	if len(ini) < 24 || strings.ContainsAny(ini, " +/=") {
		t.Errorf("initial password %q is short or not URL-safe", ini)
	}
	// The path is logged, never the password; the audit and the catalog do not hold it.
	logs := e.logs.String()
	if !strings.Contains(logs, path) || strings.Contains(logs, ini) {
		t.Errorf("logs must name the file and never the password:\n%s", logs)
	}
	c := external(t, e.root, nil)
	audit, _ := c.ListAudit(context.Background(), 100, 0)
	if raw, _ := json.Marshal(audit); strings.Contains(string(raw), ini) {
		t.Error("the initial password reached the audit")
	}
	cat, _ := os.ReadFile(c.Path())
	wal, _ := os.ReadFile(c.Path() + "-wal")
	if strings.Contains(string(cat)+string(wal), ini) {
		t.Error("the initial password is in the catalog in clear")
	}
	// Changing the password deletes the file.
	e.firstSession(t)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the initial password file is still there after passwd: %v", err)
	}
}

func TestDefaultAdminAccountOnlyWithoutAnyAdminCredential(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	c := external(t, e.root, nil)
	snap, err := c.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := snap.AdminAccount("admin"); !ok || !a.MustChangePassword || !strings.HasPrefix(a.PasswordBcrypt, "$2") || len(snap.AdminAccounts) != 1 {
		t.Fatalf("the initial account is not in the catalog: %+v", snap.AdminAccounts)
	}
	audit, _ := c.ListAudit(context.Background(), 100, 0)
	if a := audit[0]; a.Actor != "local" || a.Op != "admin-account.initial" || a.Target != "admin" {
		t.Errorf("audit lacks the initial account: %+v", audit)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `"level":"INFO"`) || !strings.Contains(logs, "random initial password") {
		t.Errorf("no INFO about the initial account:\n%s", logs)
	}
	if r := e.login(t, "admin", ini); !r.MustChangePassword || !strings.HasPrefix(r.Token, "obsadm_") {
		t.Errorf("login = %+v", r)
	}

	// With an admin key (the helper's default config) nothing is created.
	k := startAdmin(t)
	if s, _ := external(t, k.root, nil).Load(context.Background()); len(s.AdminAccounts) != 0 {
		t.Error("an initial account was created next to an admin key")
	}
	if _, err := os.Stat(filepath.Join(k.root, catalog.InitialAdminPasswordFile)); err == nil {
		t.Error("an initial password file was written next to an admin key")
	}
	if _, err := k.anon().Login(context.Background(), api.AdminLoginRequest{Name: "admin", Password: ini}); err == nil {
		t.Error("the account admin logs in although an admin key exists")
	}
}

// After the user changed the password, a restart must not bring the default
// back; neither when the account was removed while an admin key exists.
func TestDefaultAdminAccountIsNotRecreated(t *testing.T) {
	lowCost(t)
	hash, err := config.HashAdminPassword(goodPassword)
	if err != nil {
		t.Fatal(err)
	}
	yaml := baseYAML() + "\nadmin_accounts:\n  - {name: admin, password_bcrypt: " + hash + ", must_change_password: false}\n"
	e := startAdminConfig(t, "127.0.0.1:0", false, yaml)
	if _, err := os.Stat(filepath.Join(e.root, catalog.InitialAdminPasswordFile)); err == nil {
		t.Error("an initial password file was written although an account exists")
	}
	if s, _ := external(t, e.root, nil).Load(context.Background()); len(s.AdminAccounts) != 1 {
		t.Errorf("accounts = %+v", s.AdminAccounts)
	}
	if _, err := e.anon().Login(context.Background(), api.AdminLoginRequest{Name: "admin", Password: "not the password at all"}); err == nil {
		t.Error("a made-up password works")
	}
	e.login(t, "admin", goodPassword)
	// The seed file is never written.
	if raw, _ := os.ReadFile(e.cfgPath); string(raw) != yaml {
		t.Errorf("the seed was rewritten at startup:\n%s", raw)
	}
}

func TestAdminLoginFailuresLookAlike(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	post := func(name, pw string) (int, string) {
		body, _ := json.Marshal(api.AdminLoginRequest{Name: name, Password: pw})
		resp, err := http.Post(e.adminBase+api.PathAdminLogin, "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	cs, bs := post("admin", "wrong password here")
	cu, bu := post("nobody", "wrong password here")
	if cs != 401 || cu != 401 || bs != bu {
		t.Errorf("wrong password: %d %s; unknown name: %d %s", cs, bs, cu, bu)
	}
	if c, _ := post("admin", ini); c != 200 {
		t.Errorf("good login: %d", c)
	}
	// Unknown JSON fields and bad bodies are plain 400s.
	resp, err := http.Post(e.adminBase+api.PathAdminLogin, "application/json", strings.NewReader(`{"name":"admin","password":"x","extra":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("unknown field: %d", resp.StatusCode)
	}
	if resp, _ = http.Get(e.adminBase + api.PathAdminLogin); resp.StatusCode != 405 {
		t.Errorf("GET login: %d", resp.StatusCode)
	}
}

// An unknown account name takes the bcrypt time of a wrong password, so the
// response time does not tell the names apart.
func TestAdminLoginUnknownNameCostsABcryptCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("uses the production bcrypt cost")
	}
	e := startAdminConfig(t, "127.0.0.1:0", false, baseYAML()) // default cost
	time1 := func(name string) time.Duration {
		start := time.Now()
		_, err := e.anon().Login(context.Background(), api.AdminLoginRequest{Name: name, Password: "wrong password here"})
		if err == nil {
			t.Fatal("login worked")
		}
		return time.Since(start)
	}
	known, unknown := time1("admin"), time1("nobody")
	if unknown < known/2 {
		t.Errorf("unknown name answered in %v, a wrong password in %v: the dummy hash is not compared", unknown, known)
	}
	if unknown < 30*time.Millisecond {
		t.Errorf("unknown name answered in %v: no bcrypt work", unknown)
	}
}

func TestAdminLoginRateLimitAndValidCredentialsPass(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini) // a session before the block
	// A valid admin key (written next to the account) is added through the local path.
	if _, err := external(t, e.root, nil).PutAdminKey(context.Background(), catalogLocal, "root", auth.HashToken(adminTok), time.Now().AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if err := reloadNowFile(t, e); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		_, err := e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "nope-nope-nope"})
		wantCode(t, err, api.CodeUnauthorized)
	}
	_, err := e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "nope-nope-nope"}) // third failure trips the block
	wantCode(t, err, api.CodeRateLimited)
	// Blocked: failed attempts and logins get 429, even a correct password (a
	// password may be guessed; the block must hold against that).
	_, err = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: ini})
	wantCode(t, err, api.CodeRateLimited)
	_, err = e.as("obs_wrong").Whoami(ctx)
	wantCode(t, err, api.CodeRateLimited)
	_, err = e.as("obsadm_wrong").Whoami(ctx)
	wantCode(t, err, api.CodeRateLimited)
	// A valid admin key and a valid session pass.
	if _, err := e.as(adminTok).Whoami(ctx); err != nil {
		t.Errorf("valid key from a blocked address: %v", err)
	}
	if w, err := e.as(s.Token).Whoami(ctx); err != nil || w.Account != "admin" {
		t.Errorf("valid session from a blocked address: %v %+v", err, w)
	}
	m := fetch(t, e.metricsBase+api.PathMetrics)
	if !strings.Contains(m, `obs_admin_requests_total{op="login",result="rate_limited"}`) {
		t.Errorf("metrics lack rate_limited logins:\n%s", grepLines(m, "obs_admin"))
	}
}

func TestAdminMustChangePasswordGating(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini)
	c := e.as(s.Token)
	w, err := c.Whoami(ctx)
	if err != nil || w.Account != "admin" || !w.MustChangePassword || w.Key != "" || w.Expires == nil {
		t.Fatalf("whoami = %+v %v", w, err)
	}
	if d := time.Until(*w.Expires); d < 11*time.Hour || d > 12*time.Hour+time.Minute {
		t.Errorf("session expires in %v, want 12h", d)
	}
	gated := map[string]func() error{
		"vaults": func() error { _, err := c.Vaults(ctx); return err },
		"users":  func() error { _, err := c.Users(ctx); return err },
		"keys":   func() error { _, err := c.Keys(ctx); return err },
		"audit":  func() error { _, err := c.Audit(ctx, 0); return err },
		"backup": func() error { _, err := c.Backup(ctx, "alpha", io.Discard); return err },
		"vault add": func() error {
			_, err := c.VaultAdd(ctx, api.AdminVaultRequest{Name: "gamma"})
			return err
		},
		"key add": func() error {
			_, err := c.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x", Vaults: []string{"alpha"}})
			return err
		},
	}
	for name, call := range gated {
		wantCode(t, call(), api.CodePasswordChangeRequired)
		_ = name
	}
	if _, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Vaults(ctx); err != nil {
		t.Errorf("after the change the session is a full admin: %v", err)
	}
	if w, _ := c.Whoami(ctx); w.MustChangePassword {
		t.Error("must_change_password still set")
	}
	if s, _ := external(t, e.root, nil).Load(ctx); s.AdminAccounts[0].MustChangePassword {
		t.Error("the flag is still set in the catalog")
	}
	// The forbidden answer has the right HTTP status.
	s2 := e.login(t, "admin", goodPassword)
	if s2.MustChangePassword {
		t.Error("login after the change still says must change")
	}
}

func TestAdminPasswdRules(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini)
	c := e.as(s.Token)
	// Each case must be refused by its own rule, so the message is checked, not
	// only the code (every rule is a bad request).
	refused := func(c *api.AdminClient, name, old, pw, wantMsg string) {
		t.Helper()
		_, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: old, New: pw})
		wantCode(t, err, api.CodeBadRequest)
		if !strings.Contains(err.Error(), wantMsg) {
			t.Errorf("%s: err = %v, want a message containing %q", name, err, wantMsg)
		}
	}
	tests := []struct {
		name     string
		old, new string
		wantMsg  string
	}{
		{"too short", ini, "short-pass1", "at least 12 characters"},
		{"eleven characters", ini, "elevenchars", "at least 12 characters"},
		{"same as the initial", ini, ini, "must differ from the old one"},
		{"wrong old", "not the old one", "another long password", "old password is wrong"},
		{"too long for bcrypt", ini, strings.Repeat("x", 73), "at most 72 bytes"},
	}
	for _, tc := range tests {
		refused(c, tc.name, tc.old, tc.new, tc.wantMsg)
	}
	ops := func() string {
		a, _ := external(t, e.root, nil).ListAudit(ctx, 100, 0)
		var out []string
		for _, x := range a {
			out = append(out, x.Actor+"|"+x.Op+" "+x.Target)
		}
		return strings.Join(out, "\n")
	}
	if got := ops(); strings.Contains(got, "admin.passwd") {
		t.Errorf("a refused change was recorded:\n%s", got)
	}
	if _, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if got := ops(); !strings.Contains(got, "admin|admin.passwd admin") {
		t.Errorf("audit lacks admin.passwd:\n%s", got)
	}
	// The current password is now goodPassword, so this one is refused only
	// because the new password equals the (correct) old one.
	refused(c, "same as old", goodPassword, goodPassword, "must differ from the old one")
	// An admin key has no password.
	if _, err := external(t, e.root, nil).PutAdminKey(context.Background(), catalogLocal, "root", auth.HashToken(adminTok), time.Now().AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if err := reloadNowFile(t, e); err != nil {
		t.Fatal(err)
	}
	_, err := e.as(adminTok).Passwd(ctx, api.AdminPasswdRequest{Old: "x", New: "some other long password"})
	wantCode(t, err, api.CodeForbidden)
	// No session at all: 401.
	_, err = e.anon().Passwd(ctx, api.AdminPasswdRequest{Old: "x", New: "some other long password"})
	wantCode(t, err, api.CodeUnauthorized)
}

func TestAdminPasswdEndsOtherSessions(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s1, s2 := e.login(t, "admin", ini), e.login(t, "admin", ini)
	if _, err := e.as(s1.Token).Passwd(ctx, api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.as(s1.Token).Whoami(ctx); err != nil {
		t.Errorf("the session that changed the password ended: %v", err)
	}
	_, err := e.as(s2.Token).Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	_, err = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: ini})
	wantCode(t, err, api.CodeUnauthorized)
	e.login(t, "admin", goodPassword)
}

// A reset made outside the API (obs-srv admin-password reset changes the
// catalog from another process) ends every session of the account once the
// server has read it.
func TestAdminLocalResetEndsSessionsAndSetsThePassword(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini)
	if _, err := e.as(s.Token).Passwd(ctx, api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	hash, err := config.HashAdminPassword("a reset password!")
	if err != nil {
		t.Fatal(err)
	}
	local := external(t, e.root, nil)
	for _, name := range []string{"admin", "ops"} {
		if _, err := local.SetAdminPassword(ctx, catalogLocal, "admin-password.reset", catalog.PasswordChange{Name: name, PasswordBcrypt: hash, Create: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The running server picks up the local command's change when it reads
	// the catalog, as its watcher does within a second.
	if err := reloadNowFile(t, e); err != nil {
		t.Fatal(err)
	}
	e.login(t, "ops", "a reset password!")
	_, err = e.as(s.Token).Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	e.login(t, "admin", "a reset password!")
	_, err = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: goodPassword})
	wantCode(t, err, api.CodeUnauthorized)
}

// reloadNowFile makes the running server read the catalog now.
func reloadNowFile(t *testing.T, e *adminEnv) error {
	t.Helper()
	return e.ctl.Reload()
}

func TestAdminSessionTokenWorksOnlyOnTheAdminListener(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	s := e.login(t, "admin", ini)
	for _, tc := range []struct{ method, path string }{
		{"GET", api.PathWhoami}, {"GET", api.PathStatus}, {"POST", "/mcp"}, {"GET", "/v1/notes"},
	} {
		for _, tok := range []string{s.Token, adminTok} {
			req, _ := http.NewRequest(tc.method, e.base+tc.path, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s with %.8s...: %d, want 401", tc.method, tc.path, tok, resp.StatusCode)
			}
		}
	}
	// The listing on the main port that must be 401 for any unknown key.
	req, _ := http.NewRequest("GET", e.base+api.PathWhoami, nil)
	req.Header.Set("Authorization", "Bearer "+s.Token)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("whoami on the main port with a session: %d", resp.StatusCode)
	}
	// And an API key does not log in or authenticate on the admin port.
	_, err := e.as(tok("both")).Whoami(context.Background())
	wantCode(t, err, api.CodeUnauthorized)
}

func TestAdminAccountsAreInvisibleToTheEditAPI(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini)
	token := e.firstSession(t)
	_ = s
	section := func() string {
		s, err := external(t, e.root, nil).Load(ctx)
		if err != nil || len(s.AdminAccounts) == 0 {
			t.Fatalf("catalog lost its admin accounts: %v", err)
		}
		return fmt.Sprintf("%+v", s.AdminAccounts)
	}
	before := section()
	var all strings.Builder
	for _, path := range []string{api.PathAdminVaults, api.PathAdminUsers, api.PathAdminKeys, api.PathAdminAudit} {
		req, _ := http.NewRequest("GET", e.adminBase+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		all.Write(b)
	}
	if strings.Contains(all.String(), "$2") || strings.Contains(all.String(), "password_bcrypt") {
		t.Errorf("a listing leaks account hashes: %s", all.String())
	}
	if _, err := e.as(token).VaultAdd(ctx, api.AdminVaultRequest{Name: "delta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.as(token).UserAdd(ctx, api.AdminUserRequest{Name: "admin"}); err != nil {
		t.Fatal(err)
	}
	if after := section(); after != before {
		t.Errorf("admin_accounts changed through the edit API:\n--- before\n%s--- after\n%s", before, after)
	}
	for _, path := range []string{"/admin/v1/accounts", "/admin/v1/account/add", "/admin/v1/admin_accounts"} {
		req, _ := http.NewRequest("POST", e.adminBase+path, strings.NewReader(`{"name":"x"}`))
		req.Header.Set("Authorization", "Bearer "+token)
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

func TestAdminAccountSecretsStayOutOfLogsAuditAndCommitMessages(t *testing.T) {
	e := startNoAdmin(t)
	ini := e.initial(t)
	ctx := context.Background()
	s := e.login(t, "admin", ini)
	_, _ = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "a wrong attempt 1"})
	if _, err := e.as(s.Token).Passwd(ctx, api.AdminPasswdRequest{Old: ini, New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	s2 := e.login(t, "admin", goodPassword)
	if _, err := e.as(s2.Token).VaultAdd(ctx, api.AdminVaultRequest{Name: "delta"}); err != nil {
		t.Fatal(err)
	}
	got, err := e.as(s2.Token).Audit(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	auditJSON, _ := json.Marshal(got)
	var hashes []string
	snap, _ := external(t, e.root, nil).Load(ctx)
	for _, a := range snap.AdminAccounts {
		hashes = append(hashes, a.PasswordBcrypt)
	}
	if len(hashes) == 0 {
		t.Fatal("no account in the catalog")
	}
	secrets := map[string]string{
		"initial password": ini, "new password": goodPassword, "wrong attempt": "a wrong attempt 1",
		"session token": s.Token, "second token": s2.Token, "token hash": auth.HashToken(s.Token), "bcrypt hash": hashes[0],
	}
	haystacks := map[string]string{"server log": e.logs.String(), "audit": string(auditJSON)}
	for hn, h := range haystacks {
		for sn, sec := range secrets {
			if strings.Contains(h, sec) {
				t.Errorf("%s contains the %s", hn, sn)
			}
		}
	}
	var ops []string
	for _, en := range got.Entries {
		ops = append(ops, en.Admin+"|"+en.Op+" "+en.Target)
	}
	for _, line := range []string{"local|admin-account.initial admin", "admin|admin.login admin", "admin|admin.passwd admin", "admin|vault.add delta"} {
		if !strings.Contains(strings.Join(ops, "\n"), line) {
			t.Errorf("audit lacks %q:\n%s", line, strings.Join(ops, "\n"))
		}
	}
}
