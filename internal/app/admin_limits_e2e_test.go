package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// A wrong old password in passwd is a password guess like a failed login, but
// it is answered 400 and never counts toward the block: a stolen session (or a
// local program during the default window that already holds one) can guess
// the account password without limit. Each guess also holds the config lock
// for a bcrypt check.
func TestPasswdWrongOldPasswordIsRateLimited(t *testing.T) {
	e := startNoAdmin(t)
	s := e.firstSession(t)
	var last error
	for i := 0; i < 5; i++ {
		_, last = e.as(s).Passwd(context.Background(), api.AdminPasswdRequest{Old: fmt.Sprintf("guess number %d", i), New: "another long password"})
	}
	wantCode(t, last, api.CodeRateLimited) // today: bad_request ("the old password is wrong") every time
}

// The operator ran with admin keys only, then revoked the last one with the
// local command (or removed the account by hand). The next restart brings
// the initial admin account back, with only a log line.
func TestDefaultAccountNotRecreatedAfterTheLastKeyIsRevoked(t *testing.T) {
	e := startAdmin(t) // admin key "root", no account
	if strings.Contains(string(e.file(t)), "admin_accounts") {
		t.Fatal("precondition: an account exists")
	}
	if _, err := e.cfg(t).EditAdmins(func(a *[]config.Admin) error { *a = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	restartOn(t, e) // a second server started on the same config file
	if strings.Contains(string(e.file(t)), "admin_accounts") {
		t.Errorf("a restart re-created the default account after the operator revoked every admin credential:\n%s", e.file(t))
	}
}

// restartOn starts another server on e's config file (new vault root, new
// ports) and points e at its admin port.
func restartOn(t *testing.T, e *adminEnv) {
	t.Helper()
	root := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	aln, _ := net.Listen("tcp", "127.0.0.1:0")
	base := &config.Config{
		VaultDir: root, Listen: ln.Addr().String(), AdminListen: aln.Addr().String(), ConfigFile: e.cfgPath,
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
		done <- RunWith(ctx, cfg, "e2e", Options{Listener: ln, AdminListener: aln, ReloadInterval: time.Hour,
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	}()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, 10*time.Second, "readyz", func() bool {
		resp, err := http.Get("http://" + ln.Addr().String() + api.PathReadyz)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	e.adminBase = "http://" + aln.Addr().String()
}
