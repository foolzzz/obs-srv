package catalog

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestHelperProcess is not a test: the tests below run the test binary again
// with CATALOG_HELPER set, as a second process on the same catalog.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("CATALOG_HELPER")
	if mode == "" {
		t.Skip("helper process only")
	}
	dir := os.Getenv("CATALOG_DIR")
	ctx := context.Background()
	c, err := Open(ctx, Options{DataDir: dir, Logger: quiet})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	switch mode {
	case "writer":
		n, _ := strconv.Atoi(os.Getenv("CATALOG_N"))
		prefix := os.Getenv("CATALOG_PREFIX")
		for i := range n {
			name := fmt.Sprintf("%s%d", prefix, i)
			if _, err := c.AddUser(ctx, Local, name); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			if _, err := c.AddKey(ctx, Local, KeyInput{User: name, Name: "k", SHA256: hashOf(name), Vaults: []string{"a"}}); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
		}
		os.Exit(0)
	case "crash-in-change":
		// Dies with the write transaction open, after writing rows.
		_, _ = c.Change(ctx, Local, "vault.add", "doomed", func(tx *Tx) (any, error) {
			if _, err := tx.AddVault(VaultInput{Name: "doomed"}); err != nil {
				return nil, err
			}
			if _, err := tx.AddUser("doomed"); err != nil {
				return nil, err
			}
			os.Exit(3)
			return nil, nil
		})
	case "crash-in-prepare":
		// Dies after the audit row is written, while the server prepares.
		c.SetApplier(exitApplier{})
		_, _ = c.AddVault(ctx, Local, VaultInput{Name: "doomed"})
	}
	os.Exit(4)
}

type exitApplier struct{}

func (exitApplier) Prepare(context.Context, *Snapshot, *Snapshot) (Pending, error) {
	os.Exit(3)
	return nil, nil
}

func helper(t *testing.T, dir, mode string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), append([]string{"CATALOG_HELPER=" + mode, "CATALOG_DIR=" + dir}, env...)...)
	cmd.Stderr = os.Stderr
	return cmd
}

// Two writer processes and this one change the catalog at the same time;
// every change lands with its audit row, and this process's watcher applies
// the others' changes within two seconds.
func TestTwoProcessWriters(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := newCatalog(t)
	must[Vault](t)(c.AddVault(ctx, admin, VaultInput{Name: "a"}))
	a := withApplier(t, c)
	go func() { _ = c.Watch(ctx, 50*time.Millisecond) }()

	const n = 15
	var cmds []*exec.Cmd
	for _, p := range []string{"x", "y"} {
		cmd := helper(t, c.DataDir(), "writer", "CATALOG_N="+strconv.Itoa(n), "CATALOG_PREFIX="+p)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range n {
			name := fmt.Sprintf("z%d", i)
			if _, err := c.AddUser(context.Background(), admin, name); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("writer process: %v", err)
		}
	}
	wg.Wait()
	finished := time.Now()
	waitFor(t, 2*time.Second, func() bool {
		s := a.last()
		return s != nil && len(s.Users) == 3*n && len(s.Keys) == 2*n
	})
	t.Logf("applied the other processes' last change %s after they exited", time.Since(finished).Round(time.Millisecond))
	if got, want := auditCount(t, c), 1+3*n+2*n; got != want {
		t.Fatalf("audit rows = %d, want %d", got, want)
	}
}

// A process that dies in the middle of a change leaves nothing: no rows, no
// audit, and the write lock is free again.
func TestCrashMidChange(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	for _, mode := range []string{"crash-in-change", "crash-in-prepare"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := newCatalog(t)
			fixture(t, c)
			before := state(t, c)
			c.Close()
			err := helper(t, c.DataDir(), mode).Run()
			if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
				t.Fatalf("helper: %v, want exit 3", err)
			}
			c2 := openAt(t, c.DataDir(), newClock().Now)
			if got := state(t, c2); got != before {
				t.Fatal("the crashed change left a trace")
			}
			var ok string
			if err := c2.db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
				t.Fatalf("integrity: %s %v", ok, err)
			}
			must[Vault](t)(c2.AddVault(context.Background(), admin, VaultInput{Name: "doomed"}))
		})
	}
}
