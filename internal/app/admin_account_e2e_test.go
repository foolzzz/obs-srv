package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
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
	return startAdminYAML(t, "127.0.0.1:0", false, baseYAML())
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

// firstSession logs in with the default account and changes its password.
func (e *adminEnv) firstSession(t *testing.T) string {
	t.Helper()
	r := e.login(t, "admin", "admin123")
	if _, err := e.as(r.Token).Passwd(context.Background(), api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	return r.Token
}

func TestDefaultAdminAccountOnlyWithoutAnyAdminCredential(t *testing.T) {
	e := startNoAdmin(t)
	raw := string(e.file(t))
	if !strings.Contains(raw, "admin_accounts:") || !strings.Contains(raw, "must_change_password: true") || !strings.Contains(raw, "$2") {
		t.Fatalf("the default account is not in the config:\n%s", raw)
	}
	if strings.Contains(raw, "admin123") {
		t.Error("the default password is in the config in clear")
	}
	if got := e.gitIn(t, "log", "--format=%an|%s"); !strings.Contains(got, "local|admin.account.default admin") {
		t.Errorf("history lacks the default-account commit:\n%s", got)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, "default admin account") {
		t.Errorf("no WARN about the default account:\n%s", logs)
	}
	if r := e.login(t, "admin", "admin123"); !r.MustChangePassword || !strings.HasPrefix(r.Token, "obsadm_") {
		t.Errorf("login = %+v", r)
	}

	// With an admin key (the helper's default config) nothing is created.
	k := startAdmin(t)
	if strings.Contains(string(k.file(t)), "admin_accounts") {
		t.Error("a default account was created next to an admin key")
	}
	if _, err := k.anon().Login(context.Background(), api.AdminLoginRequest{Name: "admin", Password: "admin123"}); err == nil {
		t.Error("admin/admin123 logs in although an admin key exists")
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
	e := startAdminYAML(t, "127.0.0.1:0", false, yaml)
	if _, err := os.Stat(filepath.Join(e.cfgDir, ".git")); err == nil {
		t.Error("the startup wrote to the config history although an account exists")
	}
	if _, err := e.anon().Login(context.Background(), api.AdminLoginRequest{Name: "admin", Password: "admin123"}); err == nil {
		t.Error("the default password works")
	}
	e.login(t, "admin", goodPassword)
	// The file is exactly what the user wrote.
	if string(e.file(t)) != yaml {
		t.Errorf("the config was rewritten at startup:\n%s", e.file(t))
	}
}

func TestAdminLoginFailuresLookAlike(t *testing.T) {
	e := startNoAdmin(t)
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
	if c, _ := post("admin", "admin123"); c != 200 {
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
	e := startAdminYAML(t, "127.0.0.1:0", false, baseYAML()) // default cost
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
	ctx := context.Background()
	s := e.login(t, "admin", "admin123") // a session before the block
	// A valid admin key (written next to the account) is added through the local path.
	if _, err := e.cfg(t).EditAdmins(func(a *[]config.Admin) error {
		*a = append(*a, config.Admin{Name: "root", SHA256: auth.HashToken(adminTok), Expires: time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")})
		return nil
	}); err != nil {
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
	_, err = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "admin123"})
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

func (e *adminEnv) cfg(t *testing.T) *config.Config {
	t.Helper()
	base := &config.Config{VaultDir: e.root, ConfigFile: e.cfgPath, ScanInterval: time.Second, ExternalQuiet: time.Second}
	c, err := config.Reload(base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAdminMustChangePasswordGating(t *testing.T) {
	e := startNoAdmin(t)
	ctx := context.Background()
	s := e.login(t, "admin", "admin123")
	c := e.as(s.Token)
	w, err := c.Whoami(ctx)
	if err != nil || w.Account != "admin" || !w.MustChangePassword || w.Key != "" || w.Expires == nil {
		t.Fatalf("whoami = %+v %v", w, err)
	}
	if d := time.Until(*w.Expires); d < 11*time.Hour || d > 12*time.Hour+time.Minute {
		t.Errorf("session expires in %v, want 12h", d)
	}
	gated := map[string]func() error{
		"spaces": func() error { _, err := c.Spaces(ctx); return err },
		"users":  func() error { _, err := c.Users(ctx); return err },
		"keys":   func() error { _, err := c.Keys(ctx); return err },
		"audit":  func() error { _, err := c.Audit(ctx, 0); return err },
		"backup": func() error { _, err := c.Backup(ctx, "alpha", io.Discard); return err },
		"space add": func() error {
			_, err := c.SpaceAdd(ctx, api.AdminSpaceRequest{Name: "gamma"})
			return err
		},
		"key add": func() error {
			_, err := c.KeyAdd(ctx, api.AdminKeyAddRequest{User: "alice", Name: "x", Spaces: []string{"alpha"}})
			return err
		},
	}
	for name, call := range gated {
		wantCode(t, call(), api.CodePasswordChangeRequired)
		_ = name
	}
	if _, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Spaces(ctx); err != nil {
		t.Errorf("after the change the session is a full admin: %v", err)
	}
	if w, _ := c.Whoami(ctx); w.MustChangePassword {
		t.Error("must_change_password still set")
	}
	if strings.Contains(string(e.file(t)), "must_change_password: true") {
		t.Errorf("the flag is still true in the file:\n%s", e.file(t))
	}
	// The forbidden answer has the right HTTP status.
	s2 := e.login(t, "admin", goodPassword)
	if s2.MustChangePassword {
		t.Error("login after the change still says must change")
	}
}

func TestAdminPasswdRules(t *testing.T) {
	e := startNoAdmin(t)
	ctx := context.Background()
	s := e.login(t, "admin", "admin123")
	c := e.as(s.Token)
	tests := []struct {
		name     string
		old, new string
		want     api.ErrorCode
	}{
		{"too short", "admin123", "short-pass1", api.CodeBadRequest},
		{"eleven characters", "admin123", "elevenchars", api.CodeBadRequest},
		{"the default", "admin123", "admin123", api.CodeBadRequest},
		{"same as old", goodPassword, goodPassword, api.CodeBadRequest},
		{"wrong old", "not the old one", "another long password", api.CodeBadRequest},
		{"too long for bcrypt", "admin123", strings.Repeat("x", 73), api.CodeBadRequest},
	}
	for _, tc := range tests {
		_, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: tc.old, New: tc.new})
		wantCode(t, err, tc.want)
	}
	if got := e.gitIn(t, "log", "--format=%s"); strings.Contains(got, "admin.passwd") {
		t.Errorf("a refused change was recorded:\n%s", got)
	}
	if _, err := c.Passwd(ctx, api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if got := e.gitIn(t, "log", "--format=%an|%s"); !strings.Contains(got, "admin|admin.passwd admin") {
		t.Errorf("history lacks admin.passwd:\n%s", got)
	}
	// An admin key has no password.
	if _, err := e.cfg(t).EditAdmins(func(a *[]config.Admin) error {
		*a = append(*a, config.Admin{Name: "root", SHA256: auth.HashToken(adminTok), Expires: time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")})
		return nil
	}); err != nil {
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
	ctx := context.Background()
	s1, s2 := e.login(t, "admin", "admin123"), e.login(t, "admin", "admin123")
	if _, err := e.as(s1.Token).Passwd(ctx, api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.as(s1.Token).Whoami(ctx); err != nil {
		t.Errorf("the session that changed the password ended: %v", err)
	}
	_, err := e.as(s2.Token).Whoami(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	_, err = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "admin123"})
	wantCode(t, err, api.CodeUnauthorized)
	e.login(t, "admin", goodPassword)
}

// A reset made outside the API (obs-srv admin-password reset edits the file)
// ends every session of the account once the server reloads.
func TestAdminLocalResetEndsSessionsAndSetsThePassword(t *testing.T) {
	e := startNoAdmin(t)
	ctx := context.Background()
	s := e.login(t, "admin", "admin123")
	if _, err := e.as(s.Token).Passwd(ctx, api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	hash, err := config.HashAdminPassword("a reset password!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cfg(t).TransactAdminAccounts(func(a *[]config.AdminAccount) error {
		(*a)[0].PasswordBcrypt, (*a)[0].MustChangePassword = hash, false
		*a = append(*a, config.AdminAccount{Name: "ops", PasswordBcrypt: hash})
		return nil
	}, config.Steps{}); err != nil {
		t.Fatal(err)
	}
	// The running server only re-reads the file on reload, as the poll or a
	// SIGHUP does after the local command.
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

// reloadNowFile makes the running server re-read its config file.
func reloadNowFile(t *testing.T, e *adminEnv) error {
	t.Helper()
	return e.control.Reload()
}

func TestAdminSessionTokenWorksOnlyOnTheAdminListener(t *testing.T) {
	e := startNoAdmin(t)
	s := e.login(t, "admin", "admin123")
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
	ctx := context.Background()
	s := e.login(t, "admin", "admin123")
	token := e.firstSession(t)
	_ = s
	section := func() string {
		raw := string(e.file(t))
		i := strings.Index(raw, "admin_accounts:")
		if i < 0 {
			t.Fatalf("config lost its admin_accounts:\n%s", raw)
		}
		return raw[i:]
	}
	before := section()
	var all strings.Builder
	for _, path := range []string{api.PathAdminSpaces, api.PathAdminUsers, api.PathAdminKeys, api.PathAdminAudit} {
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
	if _, err := e.as(token).SpaceAdd(ctx, api.AdminSpaceRequest{Name: "delta"}); err != nil {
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
	ctx := context.Background()
	s := e.login(t, "admin", "admin123")
	_, _ = e.anon().Login(ctx, api.AdminLoginRequest{Name: "admin", Password: "a wrong attempt 1"})
	if _, err := e.as(s.Token).Passwd(ctx, api.AdminPasswdRequest{Old: "admin123", New: goodPassword}); err != nil {
		t.Fatal(err)
	}
	s2 := e.login(t, "admin", goodPassword)
	if _, err := e.as(s2.Token).SpaceAdd(ctx, api.AdminSpaceRequest{Name: "delta"}); err != nil {
		t.Fatal(err)
	}
	got, err := e.as(s2.Token).Audit(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	auditJSON, _ := json.Marshal(got)
	var hashes []string
	for _, l := range strings.Split(string(e.file(t)), "\n") {
		if _, h, ok := strings.Cut(l, "password_bcrypt: "); ok {
			hashes = append(hashes, strings.Trim(strings.Fields(strings.Trim(h, "{}"))[0], ",\"'"))
		}
	}
	if len(hashes) == 0 {
		t.Fatalf("no hash found in the config:\n%s", e.file(t))
	}
	secrets := map[string]string{
		"default password": "admin123", "new password": goodPassword, "wrong attempt": "a wrong attempt 1",
		"session token": s.Token, "second token": s2.Token, "token hash": auth.HashToken(s.Token), "bcrypt hash": hashes[0],
	}
	haystacks := map[string]string{
		"server log": e.logs.String(), "audit": string(auditJSON),
		"commit messages": e.gitIn(t, "log", "--format=%an|%ae|%B"),
	}
	for hn, h := range haystacks {
		for sn, sec := range secrets {
			if strings.Contains(h, sec) {
				t.Errorf("%s contains the %s", hn, sn)
			}
		}
	}
	// The history diffs hold the config file, so its bcrypt hash; no password or token.
	diffs := e.gitIn(t, "log", "-p", "--format=%B")
	for _, sn := range []string{"default password", "new password", "wrong attempt", "session token", "second token", "token hash"} {
		if strings.Contains(diffs, secrets[sn]) {
			t.Errorf("commit history contains the %s", sn)
		}
	}
	for _, line := range []string{"admin.account.default admin", "admin.passwd admin"} {
		if !strings.Contains(e.gitIn(t, "log", "--format=%s"), line) {
			t.Errorf("history lacks %q", line)
		}
	}
}
