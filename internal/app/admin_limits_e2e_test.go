package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/catalog"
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
// local command. The next start must not bring an initial admin account back.
func TestDefaultAccountNotRecreatedAfterTheLastKeyIsRevoked(t *testing.T) {
	e := startAdmin(t) // admin key "root", no account
	if err := external(t, e.root, nil).RevokeAdminKey(context.Background(), catalogLocal, "root"); err != nil {
		t.Fatal(err)
	}
	restartOn(t, e)
	if s, _ := external(t, e.root, nil).Load(context.Background()); len(s.AdminAccounts) != 0 {
		t.Errorf("a restart created an admin account after the operator revoked every admin credential: %+v", s.AdminAccounts)
	}
	if _, err := os.Stat(filepath.Join(e.root, catalog.InitialAdminPasswordFile)); err == nil {
		t.Error("a restart wrote an initial password file")
	}
}

// restartOn stops e's server and starts another one on the same data
// directory (new ports) and points e at it.
func restartOn(t *testing.T, e *adminEnv) {
	t.Helper()
	e.stop()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	aln, _ := net.Listen("tcp", "127.0.0.1:0")
	cfg := &config.Config{
		DataDir: e.root, Listen: ln.Addr().String(), AdminListen: aln.Addr().String(), Seed: e.cfgPath,
		ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond,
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
	e.base = "http://" + ln.Addr().String()
	e.adminBase = "http://" + aln.Addr().String()
}
