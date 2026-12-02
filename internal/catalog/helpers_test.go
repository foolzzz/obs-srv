package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// openAt opens the catalog of dataDir.
func openAt(t testing.TB, dataDir string, now func() time.Time) *Catalog {
	t.Helper()
	c, err := Open(context.Background(), Options{DataDir: dataDir, Now: now, Logger: quiet})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// newCatalog opens a catalog in a fresh data directory.
func newCatalog(t testing.TB) (*Catalog, *clock) {
	t.Helper()
	clk := newClock()
	return openAt(t, filepath.Join(t.TempDir(), "data"), clk.Now), clk
}

// hashOf returns a distinct valid sha256 for a label.
func hashOf(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

// testBcrypt is a well-formed bcrypt hash (of "password", cost 4).
const testBcrypt = "$2a$04$0xGy7Qp7j8.yPBuS3T5xQOt7YBIXqUlIHhG4C3rLx4dQf9f8a0n8W"

var admin = Actor{Name: "root-key", Source: "127.0.0.1"}

func must[T any](t testing.TB) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return v
	}
}

func auditCount(t testing.TB, c *Catalog) int {
	t.Helper()
	var n int
	if err := c.db.QueryRow(`SELECT count(*) FROM audit`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// state returns a fingerprint of everything in the catalog: snapshot hash and
// audit row count.
func state(t testing.TB, c *Catalog) string {
	t.Helper()
	s, err := c.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s/%d", s.Hash, auditCount(t, c))
}

// fixture adds vaults a and b, user alice with key k1 (bound to a) and k2
// (bound to a and b), user bob without keys, and admin key root.
func fixture(t testing.TB, c *Catalog) {
	t.Helper()
	ctx := context.Background()
	must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "a", Description: "vault a"}))
	must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "b"}))
	must[User](t)(c.AddUser(ctx, admin, "alice"))
	must[User](t)(c.AddUser(ctx, admin, "bob"))
	must[APIKey](t)(c.AddKey(ctx, admin, KeyInput{User: "alice", Name: "k1", SHA256: hashOf("k1"), Vaults: []string{"a"}}))
	must[APIKey](t)(c.AddKey(ctx, admin, KeyInput{User: "alice", Name: "k2", SHA256: hashOf("k2"), Vaults: []string{"a", "b"}}))
	must[bool](t)(c.PutAdminKey(ctx, Local, "root", hashOf("root"), c.now().Add(24*time.Hour)))
}
