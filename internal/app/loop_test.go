package app

import (
	"context"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/internal/store"
)

func TestNeedExternalCheck(t *testing.T) {
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	var untracked string
	for _, z := range zs.All() {
		if !z.Git && z.Prefix != "" {
			untracked = z.Prefix + "x.md"
		}
	}
	root := t.TempDir()
	g := gitx.New(root)
	st := store.New(root, zs, g, func() *index.Snapshot { return nil }, store.Options{})
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		changed []string
		sinceEx time.Duration
		want    bool
	}{
		{"idle and recently checked", nil, time.Second, false},
		{"change in tracked space", []string{"codex-mem/a.md"}, time.Second, true},
		{"change in root space", []string{"note.md"}, time.Second, true},
		{"change only in untracked space", []string{untracked}, time.Second, untracked == ""},
		{"safety net for invisible hidden-dir edits", nil, externalRecheck + time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{spaces: zs, store: st, lastExtScan: time.Now().Add(-tc.sinceEx)}
			if got := a.needExternalCheck(tc.changed); got != tc.want {
				t.Fatalf("needExternalCheck = %v, want %v", got, tc.want)
			}
		})
	}
}
