package catalog

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInitialAdmin(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	created, err := c.EnsureInitialAdmin(ctx, "admin", "s3cret-initial", testBcrypt)
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	p := c.InitialPasswordPath()
	if p != filepath.Join(c.DataDir(), InitialAdminPasswordFile) {
		t.Errorf("password file at %s", p)
	}
	raw, err := os.ReadFile(p)
	if err != nil || string(raw) != "s3cret-initial\n" {
		t.Fatalf("password file = %q, %v", raw, err)
	}
	if got := perm(t, p); got != 0o600 {
		t.Errorf("password file mode %o", got)
	}
	s := must[*Snapshot](t)(c.Load(ctx))
	if a, ok := s.AdminAccount("admin"); !ok || !a.MustChangePassword {
		t.Fatalf("account = %+v", a)
	}
	// Never twice.
	if created, err := c.EnsureInitialAdmin(ctx, "admin", "other", testBcrypt); err != nil || created {
		t.Fatalf("second: %v %v", created, err)
	}
	// Another account's password change or reset keeps the file.
	if _, err := c.SetAdminPassword(ctx, Local, "admin-password.reset", PasswordChange{Name: "ops", PasswordBcrypt: testBcrypt, Create: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetAdminPassword(ctx, Actor{Name: "ops", Source: "127.0.0.1"}, "admin.passwd", PasswordChange{Name: "ops", PasswordBcrypt: testBcrypt}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("another account's password change removed the initial password file: %v", err)
	}
	// Changing the initial account's password removes the file.
	if _, err := c.SetAdminPassword(ctx, Actor{Name: "admin", Source: "127.0.0.1"}, "admin.passwd", PasswordChange{Name: "admin", PasswordBcrypt: testBcrypt}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("password file still there: %v", err)
	}
	// Even with every account gone, it is not created again.
	if _, err := c.db.Exec(`DELETE FROM admin_accounts`); err != nil {
		t.Fatal(err)
	}
	if created, err := c.EnsureInitialAdmin(ctx, "admin", "again", testBcrypt); err != nil || created {
		t.Fatalf("after removal: %v %v", created, err)
	}
}

// The local reset creates a missing account and resets an existing one.
func TestResetAdminPassword(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	created, err := c.SetAdminPassword(ctx, Local, "admin-password.reset", PasswordChange{Name: "ops", PasswordBcrypt: testBcrypt, Create: true})
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	other := "$2a$04$" + strings.Repeat("a", 53)
	created, err = c.SetAdminPassword(ctx, Local, "admin-password.reset", PasswordChange{Name: "ops", PasswordBcrypt: other, Create: true})
	if err != nil || created {
		t.Fatalf("reset: %v %v", created, err)
	}
	s := must[*Snapshot](t)(c.Load(ctx))
	if a, _ := s.AdminAccount("ops"); a.PasswordBcrypt != other || a.MustChangePassword {
		t.Fatalf("account = %+v", a)
	}
}

func TestInitialAdminSkippedWithCredentials(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	must[bool](t)(c.PutAdminKey(ctx, Local, "k", hashOf("k"), c.now().Add(time.Hour)))
	if created, err := c.EnsureInitialAdmin(ctx, "admin", "pw", testBcrypt); err != nil || created {
		t.Fatalf("created %v %v", created, err)
	}
	if _, err := os.Stat(c.InitialPasswordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("password file written without an account")
	}
}

// A catalog that had an admin key, now revoked, does not get the initial
// account: the operator removed the last credential on purpose.
func TestInitialAdminNotAfterTheLastKeyIsRevoked(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	must[bool](t)(c.PutAdminKey(ctx, Local, "k", hashOf("k"), c.now().Add(time.Hour)))
	if err := c.RevokeAdminKey(ctx, Local, "k"); err != nil {
		t.Fatal(err)
	}
	if created, err := c.EnsureInitialAdmin(ctx, "admin", "pw", testBcrypt); err != nil || created {
		t.Fatalf("created %v %v", created, err)
	}
}

func TestInitialAdminCommitFailureRemovesFile(t *testing.T) {
	c, _ := newCatalog(t)
	commitHook = func() error { return errors.New("disk full") }
	defer func() { commitHook = nil }()
	if _, err := c.EnsureInitialAdmin(context.Background(), "admin", "pw", testBcrypt); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(c.InitialPasswordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("password file left behind by a failed commit")
	}
	if s := must[*Snapshot](t)(c.Load(context.Background())); len(s.AdminAccounts) != 0 {
		t.Fatal("account committed")
	}
}

// A backup taken while writers run is a consistent, private, openable copy:
// every user in it has its audit row in it.
func TestBackupUnderLoad(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := newCatalog(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ctx.Err() == nil; i++ {
			if _, err := c.AddUser(context.Background(), admin, "u"+strconv.Itoa(i)); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 5 {
		b, err := c.Backup(context.Background(), Actor{Name: "ops", Source: "127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := perm(t, b.Name()); got != 0o600 {
			t.Errorf("backup mode %o", got)
		}
		if b.Size <= 0 {
			t.Errorf("size %d", b.Size)
		}
		db, err := sql.Open("sqlite", b.Name())
		if err != nil {
			t.Fatal(err)
		}
		var ok string
		var users, rows int
		if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
			t.Errorf("integrity: %s %v", ok, err)
		}
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM audit WHERE op = 'user.add')`).Scan(&users, &rows); err != nil {
			t.Fatal(err)
		}
		if users != rows {
			t.Errorf("backup has %d users but %d user.add rows", users, rows)
		}
		db.Close()
		dir := filepath.Dir(b.Name())
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("backup scratch directory left behind")
		}
	}
	cancel()
	wg.Wait()
	// The writer can add more than one page of rows, so read every page.
	n := 0
	for before := int64(0); ; {
		entries := must[[]AuditEntry](t)(c.ListAudit(context.Background(), MaxAuditPage, before))
		if len(entries) == 0 {
			break
		}
		for _, e := range entries {
			if e.Op == "catalog.backup" {
				n++
			}
		}
		before = entries[len(entries)-1].ID
	}
	if n != 5 {
		t.Errorf("%d catalog.backup rows, want 5", n)
	}
}

func TestStaleBackupsRemovedOnOpen(t *testing.T) {
	c, _ := newCatalog(t)
	stale := filepath.Join(c.DataDir(), backupPrefix+"123")
	live := filepath.Join(c.DataDir(), backupPrefix+"456")
	for _, d := range []string{stale, live} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * staleBackupAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	c.Close()
	openAt(t, c.DataDir(), newClock().Now)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale backup directory not removed")
	}
	// A recent one may be another process's running backup.
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("a recent backup directory was removed: %v", err)
	}
}

// A dry run that wrote the initial password file, followed by a real run that
// finds an admin credential (made by another process in between), leaves no
// password file behind.
func TestInitialAdminDryRunFileRemovedWhenTheChangeIsDropped(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	a := withApplier(t, c)
	other := openAt(t, c.DataDir(), newClock().Now)
	var once sync.Once
	a.mu.Lock()
	a.prepareFn = func(_, _ *Snapshot) error {
		// Between the dry run and the real write: another process adds an admin key.
		once.Do(func() {
			if _, err := other.PutAdminKey(ctx, Local, "k", hashOf("k"), other.now().Add(time.Hour)); err != nil {
				t.Error(err)
			}
		})
		return nil
	}
	a.mu.Unlock()
	created, err := c.EnsureInitialAdmin(ctx, "admin", "pw", testBcrypt)
	if err != nil || created {
		t.Fatalf("created %v %v", created, err)
	}
	if _, err := os.Stat(c.InitialPasswordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the dry run's password file was left behind: %v", err)
	}
	if s := must[*Snapshot](t)(c.Load(ctx)); len(s.AdminAccounts) != 0 {
		t.Fatalf("accounts = %+v", s.AdminAccounts)
	}
}
