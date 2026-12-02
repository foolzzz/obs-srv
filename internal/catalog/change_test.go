package catalog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeApplier records what it is asked to do.
type fakeApplier struct {
	mu        sync.Mutex
	c         *Catalog
	prepareFn func(prev, next *Snapshot) error // nil = succeed
	prepared  int
	committed []*Snapshot
	aborted   int
	// onCommit runs inside Commit (to check what is visible at that point).
	onCommit func(next *Snapshot)
}

type fakePending struct {
	a    *fakeApplier
	next *Snapshot
}

func (a *fakeApplier) Prepare(_ context.Context, prev, next *Snapshot) (Pending, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prepared++
	if a.prepareFn != nil {
		if err := a.prepareFn(prev, next); err != nil {
			return nil, err
		}
	}
	return &fakePending{a: a, next: next}, nil
}

func (p *fakePending) Commit() {
	if p.a.onCommit != nil {
		p.a.onCommit(p.next)
	}
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	p.a.committed = append(p.a.committed, p.next)
}

func (p *fakePending) Abort() {
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	p.a.aborted++
}

func (a *fakeApplier) last() *Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.committed) == 0 {
		return nil
	}
	return a.committed[len(a.committed)-1]
}

func (a *fakeApplier) counts() (prepared, committed, aborted int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prepared, len(a.committed), a.aborted
}

func withApplier(t *testing.T, c *Catalog) *fakeApplier {
	t.Helper()
	a := &fakeApplier{c: c}
	c.SetApplier(a)
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestChangeCommitsThenApplies(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	a := withApplier(t, c)
	var sawCommitted atomic.Bool
	a.onCommit = func(next *Snapshot) {
		// By the time a snapshot goes live, it is committed and current.
		s, err := c.Load(ctx)
		sawCommitted.Store(err == nil && s.Hash == next.Hash && c.Snapshot() == next)
	}
	a.prepareFn = func(prev, next *Snapshot) error {
		if _, ok := next.Vault("a"); !ok {
			return fmt.Errorf("next lacks the new vault")
		}
		if _, ok := prev.Vault("a"); ok {
			return fmt.Errorf("prev already has it")
		}
		return nil
	}
	must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "a"}))
	if !sawCommitted.Load() {
		t.Fatal("the snapshot went live before it was committed")
	}
	p, cm, ab := a.counts()
	if p != 2 || cm != 2 || ab != 0 {
		t.Fatalf("prepared %d, committed %d, aborted %d", p, cm, ab)
	}
}

func TestChangeFailuresLeaveNoTrace(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name      string
		setup     func(a *fakeApplier)
		commitErr error
		wantKind  Kind
		wantApply bool
		wantAbort int
	}{
		{name: "validation", wantKind: Conflict},
		{name: "prepare fails", setup: func(a *fakeApplier) {
			a.prepareFn = func(_, _ *Snapshot) error { return errors.New("cannot create directory") }
		}, wantApply: true},
		{name: "commit fails", commitErr: errors.New("disk full"), wantAbort: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newCatalog(t)
			fixture(t, c)
			a := withApplier(t, c)
			if tt.setup != nil {
				tt.setup(a)
			}
			if tt.commitErr != nil {
				commitHook = func() error { return tt.commitErr }
				defer func() { commitHook = nil }()
			}
			before, applied := state(t, c), c.Snapshot()
			name := "c"
			if tt.wantKind == Conflict {
				name = "a"
			}
			_, err := c.AddVault(ctx, admin, VaultInput{Name: name})
			if err == nil {
				t.Fatal("no error")
			}
			if KindOf(err) != tt.wantKind {
				t.Errorf("kind = %q, want %q (%v)", KindOf(err), tt.wantKind, err)
			}
			var ae *ApplyError
			if errors.As(err, &ae) != tt.wantApply {
				t.Errorf("apply error = %v, want %v", errors.As(err, &ae), tt.wantApply)
			}
			if state(t, c) != before {
				t.Error("the failed change left a trace in the catalog")
			}
			if c.Snapshot() != applied {
				t.Error("the applied snapshot changed")
			}
			_, cm, ab := a.counts()
			if ab != tt.wantAbort || cm != 1 { // the first refresh only
				t.Errorf("aborted %d (want %d), committed %d (want 1)", ab, tt.wantAbort, cm)
			}
		})
	}
}

// A change is not cut short by its caller going away.
func TestChangeIgnoresCancellation(t *testing.T) {
	c, _ := newCatalog(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := c.Change(ctx, admin, "user.add", "x", func(tx *Tx) (any, error) {
		cancel()
		_, err := tx.AddUser("x")
		return nil, err
	})
	if err != nil {
		t.Fatalf("cancelled mid-way: %v", err)
	}
	if s := must[*Snapshot](t)(c.Load(context.Background())); len(s.Users) != 1 {
		t.Fatal("user not added")
	}
}

func TestHooks(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var got []string
	dir := t.TempDir()
	c, err := Open(ctx, Options{DataDir: dir, Logger: quiet, Hooks: Hooks{
		Change: func(op, result string, _ time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, op+":"+result)
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.AddUser(ctx, admin, "u")
	_, _ = c.AddUser(ctx, admin, "u")
	_, _ = c.AddUser(ctx, admin, "bad name")
	mu.Lock()
	defer mu.Unlock()
	want := []string{"user.add:ok", "user.add:conflict", "user.add:invalid"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hooks = %v, want %v", got, want)
	}
}

// Changes made before the applier is set (the seed, the initial admin) are
// applied by the first Refresh after SetApplier.
func TestSetApplierThenRefreshAppliesEverything(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	fixture(t, c)
	a := &fakeApplier{c: c}
	c.SetApplier(a)
	if c.Snapshot() != nil {
		t.Fatal("a new applier starts with an applied snapshot")
	}
	if changed, err := c.Refresh(ctx); err != nil || !changed {
		t.Fatalf("refresh: %v %v", changed, err)
	}
	if s := a.last(); s == nil || len(s.Vaults) != 2 {
		t.Fatalf("applied = %+v", s)
	}
}

func TestRefresh(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	a := withApplier(t, c)
	// Nothing changed: no new snapshot.
	if changed, err := c.Refresh(ctx); err != nil || changed {
		t.Fatalf("refresh of an unchanged catalog: %v %v", changed, err)
	}
	// A second handle on the same file stands in for another process.
	other := openAt(t, c.DataDir(), newClock().Now)
	must[User](t)(other.AddUser(ctx, Local, "carol"))
	a.prepareFn = func(_, _ *Snapshot) error { return errors.New("not now") }
	if _, err := c.Refresh(ctx); err == nil {
		t.Fatal("a failed prepare did not fail the refresh")
	}
	if _, ok := c.Snapshot().User("carol"); ok {
		t.Fatal("a failed refresh changed the applied snapshot")
	}
	a.prepareFn = nil
	if changed, err := c.Refresh(ctx); err != nil || !changed {
		t.Fatalf("refresh: %v %v", changed, err)
	}
	if _, ok := c.Snapshot().User("carol"); !ok {
		t.Fatal("refresh did not apply the other writer's change")
	}
}

// Watch notices another connection's commits within its interval, retries a
// failed apply without a new commit, and ignores this process's own commits.
func TestWatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := newCatalog(t)
	a := withApplier(t, c)
	done := make(chan error, 1)
	go func() { done <- c.Watch(ctx, 10*time.Millisecond) }()

	other := openAt(t, c.DataDir(), newClock().Now)
	must[User](t)(other.AddUser(context.Background(), Local, "carol"))
	waitFor(t, 2*time.Second, func() bool { s := a.last(); return s != nil && hasUser(s, "carol") })

	// Own commits: applied by the change itself; the watcher adds nothing.
	_, cm, _ := a.counts()
	must[User](t)(c.AddUser(context.Background(), admin, "dave"))
	time.Sleep(100 * time.Millisecond)
	if _, cm2, _ := a.counts(); cm2 != cm+1 {
		t.Fatalf("own change applied %d times", cm2-cm)
	}

	// A failing apply is retried on the next tick.
	var fails atomic.Int32
	fails.Store(3)
	a.mu.Lock()
	a.prepareFn = func(_, _ *Snapshot) error {
		if fails.Add(-1) >= 0 {
			return errors.New("transient")
		}
		return nil
	}
	a.mu.Unlock()
	must[User](t)(other.AddUser(context.Background(), Local, "erin"))
	waitFor(t, 2*time.Second, func() bool { s := a.last(); return s != nil && hasUser(s, "erin") })

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func hasUser(s *Snapshot, name string) bool { _, ok := s.User(name); return ok }

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %s", d)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Many goroutines change the catalog at once (run with -race): every change
// lands, in order, with exactly one audit row each.
func TestConcurrentChanges(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "a"}))
	a := withApplier(t, c)
	const workers, each = 8, 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				name := fmt.Sprintf("u%d-%d", w, i)
				if _, err := c.AddUser(ctx, admin, name); err != nil {
					errs <- err
					continue
				}
				if _, err := c.AddKey(ctx, admin, KeyInput{User: name, Name: "k", SHA256: hashOf(name), Vaults: []string{"a"}}); err != nil {
					errs <- err
				}
				_ = c.Snapshot() // readers run alongside
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	s := must[*Snapshot](t)(c.Load(ctx))
	if len(s.Users) != workers*each || len(s.Keys) != workers*each {
		t.Fatalf("users %d keys %d", len(s.Users), len(s.Keys))
	}
	if n := auditCount(t, c); n != 1+2*workers*each {
		t.Fatalf("audit rows = %d, want %d", n, 1+2*workers*each)
	}
	if c.Snapshot().Hash != s.Hash || a.last().Hash != s.Hash {
		t.Fatal("the applied snapshot is not the last committed one")
	}
}
