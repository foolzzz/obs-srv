package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// The forced-change flow runs Login, two interactive no-echo prompts, Passwd
// and Login again under one context with loginTimeout (15 s), created before
// the prompts. A person who takes more than 15 s to read the notice and type a
// new password twice gets "cannot reach ...: context deadline exceeded" and
// the first login fails.
func TestForcedChangeSurvivesASlowTypist(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past loginTimeout")
	}
	exp := time.Now().UTC().Add(12 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		buf.ReadFrom(r.Body)
		switch r.URL.Path {
		case api.PathAdminLogin:
			must := strings.Contains(buf.String(), "initial-password-1")
			fmt.Fprintf(w, `{"token":"obsadm_x","expires_at":%q,"must_change_password":%v}`, exp.Format(time.RFC3339), must)
		case api.PathAdminPasswd:
			fmt.Fprint(w, `{"name":"admin"}`)
		case api.PathAdminWhoami:
			fmt.Fprintf(w, `{"key":"","account":"admin","expires":%q}`, exp.Format(time.RFC3339))
		}
	}))
	defer srv.Close()
	home := t.TempDir()
	secrets := []string{"initial-password-1", "brand-new-password", "brand-new-password"}
	var out, errb bytes.Buffer
	e := &env{
		stdin: strings.NewReader(srv.URL + "\n\n"), stdout: &out, stderr: &errb,
		getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
		isTTY: func() bool { return true },
		readSecret: func() (string, error) {
			s := secrets[0]
			secrets = secrets[1:]
			if len(secrets) == 1 { // the first "New password:" prompt: the person thinks
				time.Sleep(loginTimeout + time.Second)
			}
			return s, nil
		},
	}
	if code := run(context.Background(), e, []string{"admin", "login"}); code != exitOK {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

// OBS_ADMIN_KEY holds a session that ran out. A new login would be saved to the
// config file behind the environment, so the CLI does not offer one: it says
// what to do (exit 2) and writes nothing.
func TestExpiredSessionFromEnvironment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":{"code":"unauthorized","message":"missing or invalid bearer token"}}`)
	}))
	defer srv.Close()
	home := t.TempDir()
	environ := map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": "obsadm_stale"}
	r, asked := runLogin(t, loginOpts{home: home, environ: environ, tty: true, stdin: "\n\n", secret: "some-password-12"}, "admin", "vault", "list")
	if r.code != exitUsage || !strings.Contains(r.stderr, "OBS_ADMIN_KEY") || *asked {
		t.Errorf("exit %d %q (password asked: %v)", r.code, r.stderr, *asked)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Error("the config dir was written")
	}
}
