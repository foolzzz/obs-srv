package app

// Regression test, no injection: the real `obs-srv admin-key` binary runs
// while admin API writes are in flight (an attacker holding a stolen admin key
// can keep them in flight). Both write the catalog in transactions that
// SQLite serialises, so the local command always succeeds, a revoked admin
// key never comes back, and the server stops accepting it once it has read
// the catalog.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestLocalRevokeRacesAdminAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "obs-srv")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/obs-srv").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	e := startAdmin(t)
	ctx := context.Background()
	local := func(args ...string) (string, error) {
		cmd := exec.Command(bin, append([]string{"admin-key"}, args...)...)
		cmd.Env = append(os.Environ(), "OBS_SEED="+e.cfgPath, "OBS_DATA_DIR="+e.root)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	var resurrected, localFail int
	var apiFail atomic.Int64
	for round := 0; round < 40; round++ {
		out, err := local("gen", "--name", "stolen", "--expires", "30d")
		if err != nil {
			t.Fatalf("round %d gen: %v %s", round, err, out)
		}
		stolen := ""
		for _, l := range strings.Split(out, "\n") {
			if k, ok := strings.CutPrefix(l, "key:"); ok {
				stolen = strings.TrimSpace(k)
			}
		}
		var stop atomic.Bool
		var wg sync.WaitGroup
		var okDescs sync.Map
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				d := fmt.Sprintf("r%d-%d", round, i)
				if _, err := e.admin.VaultUpdate(ctx, api.AdminVaultRequest{Name: "beta", Description: d}); err != nil {
					apiFail.Add(1)
				} else {
					okDescs.Store(d, true)
				}
			}
		}()
		time.Sleep(20 * time.Millisecond)
		out, err = local("revoke", "--name", "stolen")
		time.Sleep(50 * time.Millisecond)
		stop.Store(true)
		wg.Wait()
		snap, lerr := external(t, e.root, nil).Load(ctx)
		if lerr != nil {
			t.Fatal(lerr)
		}
		if err != nil {
			if localFail == 0 {
				t.Logf("round %d: local revoke failed: %s", round, strings.TrimSpace(out))
			}
			localFail++
			continue
		}
		if len(snap.AdminKeys) != 1 {
			resurrected++
			t.Logf("round %d: revoke printed %q but the admin key is back", round, strings.TrimSpace(out))
			// clean up for the next round
			_, _ = local("revoke", "--name", "stolen")
			continue
		}
		if err := e.ctl.Reload(); err != nil {
			t.Fatal(err)
		}
		if _, err := (&api.AdminClient{BaseURL: e.adminBase, Token: stolen}).Whoami(ctx); !api.IsCode(err, api.CodeUnauthorized) && !api.IsCode(err, api.CodeRateLimited) {
			t.Fatalf("round %d: the revoked key still works on the server: %v", round, err)
		}
	}
	t.Logf("resurrected=%d localRevokeFailed=%d apiCallsFailed=%d", resurrected, localFail, apiFail.Load())
	if resurrected > 0 {
		t.Fatalf("a locally revoked admin key came back in %d of 40 rounds", resurrected)
	}
	if localFail > 0 {
		t.Fatalf("the local revoke failed in %d of 40 rounds", localFail)
	}
	if apiFail.Load() > 0 {
		t.Fatalf("%d admin API calls failed while the local command ran", apiFail.Load())
	}
}
