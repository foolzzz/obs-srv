package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type clockEnv struct {
	h        http.Handler
	mu       sync.Mutex
	now      time.Time
	accounts []config.AdminAccount
	n        int
}

func newClockEnv(t *testing.T, pw string, must bool) *clockEnv {
	t.Helper()
	old := config.AdminBcryptCost
	config.AdminBcryptCost = 4
	t.Cleanup(func() { config.AdminBcryptCost = old })
	hash, err := config.HashAdminPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	e := &clockEnv{now: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), accounts: []config.AdminAccount{{Name: "admin", PasswordBcrypt: hash, MustChangePassword: must}}}
	e.h = New(Deps{
		Config:   &config.Config{ConfigFile: filepath.Join(t.TempDir(), "config.yaml")},
		Accounts: func() []config.AdminAccount { e.mu.Lock(); defer e.mu.Unlock(); return e.accounts },
		Now:      func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now },
	})
	return e
}

func (e *clockEnv) advance(d time.Duration) { e.mu.Lock(); e.now = e.now.Add(d); e.mu.Unlock() }

func (e *clockEnv) do(method, path, token, body string) (int, string) {
	req := httptest.NewRequest(method, "http://admin.example"+path, strings.NewReader(body))
	e.n++
	req.RemoteAddr = fmt.Sprintf("10.1.%d.%d:5555", e.n/250, e.n%250) // one address per call: the rate limit has its own tests
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (e *clockEnv) login(t *testing.T, pw string) api.AdminLoginResponse {
	t.Helper()
	code, body := e.do("POST", api.PathAdminLogin, "", `{"name":"admin","password":"`+pw+`"}`)
	if code != 200 {
		t.Fatalf("login: %d %s", code, body)
	}
	var r api.AdminLoginResponse
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSessionExpiresAfterTwelveHours(t *testing.T) {
	e := newClockEnv(t, "a long enough password", false)
	r := e.login(t, "a long enough password")
	if !strings.HasPrefix(r.Token, "obsadm_") || len(r.Token) != len("obsadm_")+43 {
		t.Errorf("token = %q", r.Token)
	}
	if want := e.now.Add(12 * time.Hour); !r.ExpiresAt.Equal(want) {
		t.Errorf("expires_at = %v, want %v", r.ExpiresAt, want)
	}
	tests := []struct {
		after time.Duration
		want  int
	}{
		{0, 200}, {11*time.Hour + 59*time.Minute, 200}, {2 * time.Minute, 401}, {-time.Hour, 401}, // gone for good once expired
	}
	for _, tc := range tests {
		e.advance(tc.after)
		if code, body := e.do("GET", api.PathAdminWhoami, r.Token, ""); code != tc.want {
			t.Errorf("after +%v: %d %s, want %d", tc.after, code, body, tc.want)
		}
	}
	// A new login after the expiry works.
	e.login(t, "a long enough password")
}

func TestSessionEndsWhenTheAccountIsRemovedOrItsPasswordChanged(t *testing.T) {
	e := newClockEnv(t, "a long enough password", false)
	r := e.login(t, "a long enough password")
	orig := e.accounts
	e.mu.Lock()
	e.accounts = nil
	e.mu.Unlock()
	if code, _ := e.do("GET", api.PathAdminWhoami, r.Token, ""); code != 401 {
		t.Errorf("removed account: %d", code)
	}
	e.mu.Lock()
	e.accounts = orig
	e.mu.Unlock()
	if code, _ := e.do("GET", api.PathAdminWhoami, r.Token, ""); code != 401 {
		t.Errorf("a session that was ended comes back: %d", code)
	}
	r = e.login(t, "a long enough password")
	h2, _ := config.HashAdminPassword("another long password")
	e.mu.Lock()
	e.accounts = []config.AdminAccount{{Name: "admin", PasswordBcrypt: h2}}
	e.mu.Unlock()
	if code, _ := e.do("GET", api.PathAdminWhoami, r.Token, ""); code != 401 {
		t.Errorf("hash changed under the session: %d", code)
	}
}

func TestMustChangeIsReadFromTheLiveAccount(t *testing.T) {
	e := newClockEnv(t, "initial-password-123", true)
	r := e.login(t, "initial-password-123")
	if code, body := e.do("GET", api.PathAdminSpaces, r.Token, ""); code != 403 || !strings.Contains(body, "password_change_required") {
		t.Errorf("gated call: %d %s", code, body)
	}
	if code, _ := e.do("GET", api.PathAdminWhoami, r.Token, ""); code != 200 {
		t.Errorf("whoami: %d", code)
	}
}

func TestLoginDoesNotAcceptOtherCredentials(t *testing.T) {
	e := newClockEnv(t, "a long enough password", false)
	if code, _ := e.do("POST", api.PathAdminLogin, "garbage", `{"name":"admin","password":"a long enough password"}`); code != 200 {
		t.Errorf("a stray bearer header must not matter for login: %d", code)
	}
	// Bodies without a valid name and password never log in (a few of them
	// are failed attempts and get the address blocked, which is fine here).
	for _, body := range []string{``, `{}`, `{"name":"admin"}`, `not json`} {
		if code, _ := e.do("POST", api.PathAdminLogin, "", body); code == 200 {
			t.Errorf("login with %q succeeded", body)
		}
	}
}
