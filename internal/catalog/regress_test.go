package catalog

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A commit by another process that lands after the server's startup Refresh
// but before Watch reads its first data_version is never applied: Watch takes
// that value as its baseline. Here: a local `admin-key revoke` during startup.
func TestWatchAppliesACommitBeforeItsBaseline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := newCatalog(t)
	fixture(t, c)
	a := withApplier(t, c) // the startup Refresh in app.RunWith

	other := openAt(t, c.DataDir(), newClock().Now) // the local command
	if err := other.RevokeAdminKey(ctx, Local, "root"); err != nil {
		t.Fatal(err)
	}

	go func() { _ = c.Watch(ctx, 10*time.Millisecond) }() // started later in RunWith
	time.Sleep(500 * time.Millisecond)                    // 50 ticks
	if n := len(a.last().AdminKeys); n != 0 {
		t.Fatalf("revoked admin key still served after 50 watch ticks (%d admin keys live)", n)
	}
}

// The seed is imported whenever the catalog is empty, not once: a catalog
// that was seeded and later emptied by the operator (last vault removed,
// last admin key revoked) takes the seed again on the next start or local
// command, bringing back the revoked admin key.
func TestSeedNotReimportedAfterTheCatalogWasEmptied(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	data := filepath.Join(t.TempDir(), "data")
	c := openAt(t, data, clk.Now)
	raw := "vaults:\n  - {name: notes}\nspaces: []\nadmins:\n  - {name: root, sha256: " + hashOf("root") + ", expires: 2027-06-01}\n"
	s, err := ParseSeed("/etc/obs-srv/config.yaml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Import(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RemoveVault(ctx, Actor{Name: "root", Source: "127.0.0.1"}, "notes", false); err != nil {
		t.Fatal(err)
	}
	if err := c.RevokeAdminKey(ctx, Local, "root"); err != nil { // e.g. the key leaked
		t.Fatal(err)
	}
	// Next boot: app.Bootstrap sees snap.Empty() with the seed still mounted.
	if _, err := c.Import(ctx, s, nil); err == nil {
		snap, _ := c.Load(ctx)
		t.Fatalf("seed imported a second time; revoked admin keys are back: %d", len(snap.AdminKeys))
	}
}

// Change keeps its IMMEDIATE transaction (the cross-process write lock) open
// while the applier prepares. In the server, Prepare rebuilds the index of a
// vault whose spaces changed, or waits on host.mu for a running admin import
// (host.importVault holds it through the index rebuild of the imported vault).
// Meanwhile a local command cannot even open the catalog (Open migrates in an
// IMMEDIATE transaction) and gives up after its busy timeout (10s in
// production, 1s here): the local revoke is the break-glass path.
func TestPrepareDoesNotHoldTheWriteLock(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	a := withApplier(t, c)
	started := make(chan struct{})
	var once sync.Once
	a.mu.Lock()
	a.prepareFn = func(_, _ *Snapshot) error {
		// The revoke below commits while this change is being prepared, so it
		// is prepared again on the new content: only the first call signals.
		once.Do(func() { close(started) })
		time.Sleep(2 * time.Second) // a long index rebuild, or an import holding host.mu
		return nil
	}
	a.mu.Unlock()
	done := make(chan error, 1)
	go func() { _, err := c.AddUser(ctx, admin, "zed"); done <- err }()
	<-started
	other, err := Open(ctx, Options{DataDir: c.DataDir(), BusyTimeout: time.Second, Logger: quiet})
	if err == nil {
		defer other.Close()
		err = other.RevokeAdminKey(ctx, Local, "root")
	}
	addErr := <-done
	if err != nil {
		t.Fatalf("a local admin-key revoke fails while the server prepares an unrelated change: %v", err)
	}
	if addErr != nil {
		t.Fatalf("the change prepared around the revoke failed: %v", addErr)
	}
	// Both landed, and the applied snapshot has both.
	s := a.last()
	if _, ok := s.User("zed"); !ok || len(s.AdminKeys) != 0 {
		t.Fatalf("applied snapshot: user zed %v, admin keys %d", ok, len(s.AdminKeys))
	}
}

// Watch keeps trying when it cannot get a connection or read data_version,
// and counts each failure as a refresh error.
func TestWatchRetriesAndCountsFailures(t *testing.T) {
	var mu sync.Mutex
	errs := 0
	c, err := Open(context.Background(), Options{DataDir: filepath.Join(t.TempDir(), "data"), Logger: quiet, Hooks: Hooks{
		Refresh: func(result string) {
			if result == "error" {
				mu.Lock()
				errs++
				mu.Unlock()
			}
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.Close() // every connection now fails
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Watch(ctx, 5*time.Millisecond) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Watch returned %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if errs < 2 {
		t.Fatalf("%d failures counted, want several retries", errs)
	}
}
