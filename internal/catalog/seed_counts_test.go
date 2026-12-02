package catalog

import (
	"context"
	"encoding/json"
	"testing"
)

// With an applier set (the server since the S1 fix), Change runs fn twice:
// a dry run and the real write. Import's fn adds to counters declared
// outside it, so the returned result, the "catalog seeded" log line and the
// seed audit row's detail count every object twice.
func TestSeedCountsOnceWithAnApplier(t *testing.T) {
	ctx := context.Background()
	c, _ := newCatalog(t)
	withApplier(t, c)
	raw := "vaults:\n  - {name: notes}\nspaces: []\nusers:\n  - name: alice\n    keys:\n      - {name: k1, sha256: " + hashOf("k1") + ", vaults: [notes]}\n"
	s, err := ParseSeed("/etc/obs-srv/config.yaml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Import(ctx, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := c.ListAudit(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	var detail SeedResult
	for _, e := range entries {
		if e.Op == "seed" {
			_ = json.Unmarshal([]byte(e.Detail), &detail)
		}
	}
	if res.Vaults != 1 || res.Users != 1 || res.Keys != 1 || detail.Vaults != 1 || detail.Keys != 1 {
		t.Fatalf("seed of 1 vault, 1 user, 1 key reported as result %+v, audit detail %+v", res, detail)
	}
}
