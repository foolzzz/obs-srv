package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/config"
)

// A seed whose vault cannot be built (here: a directory that cannot be
// created; in practice an old explicit dir such as /vault/notes on a
// read-only root filesystem) is committed by Bootstrap before any vault is
// prepared. The first start then fails, and every later start fails the same
// way: the catalog is no longer empty, so a corrected seed is ignored, and the
// vault directory cannot be changed without a running server. docs/deploy.md
// says "Nothing has been written, so fix the seed ... and restart".
func TestSeedNotCommittedWhenItsVaultsCannotBePrepared(t *testing.T) {
	data := t.TempDir()
	blocked := t.TempDir()
	if err := os.Chmod(blocked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(blocked, 0o700) })
	seed := filepath.Join(t.TempDir(), "config.yaml")
	write := func(dir string) {
		raw := "vaults:\n  - {name: notes, dir: " + dir + "}\nspaces: []\n"
		if err := os.WriteFile(seed, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func() error {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		mln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{DataDir: data, Seed: seed, Listen: ln.Addr().String(), ScanInterval: 50 * time.Millisecond, ExternalQuiet: 200 * time.Millisecond}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return RunWith(ctx, cfg, "e2e", Options{Listener: ln, MetricsListener: mln, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	}

	write(filepath.Join(blocked, "notes"))
	if err := run(); err == nil {
		t.Skip("the vault directory could be created (running as root?)")
	}
	snap, err := external(t, data, nil).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Empty() {
		t.Errorf("the server refused to start, yet the seed was committed: %d vaults in the catalog", len(snap.Vaults))
	}
	// The documented recovery: fix the seed and start again.
	write(filepath.Join(t.TempDir(), "notes"))
	if err := run(); err != nil {
		t.Fatalf("after fixing the seed the server still does not start: %v", err)
	}
}
