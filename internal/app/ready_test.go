package app

import (
	"context"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
)

func TestReadyRequiresSnapshotAndRecentScan(t *testing.T) {
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{ix: index.New("../../testdata/vault", zs), readyWindow: 30 * time.Second}

	if ok, reason := a.ready(); ok || reason == "" {
		t.Fatalf("before the first build: ready=%v reason=%q", ok, reason)
	}
	if err := a.ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.lastScan.Store(time.Now().UnixNano())
	if ok, reason := a.ready(); !ok {
		t.Fatalf("fresh scan: not ready (%s)", reason)
	}
	a.lastScan.Store(time.Now().Add(-time.Minute).UnixNano())
	if ok, reason := a.ready(); ok || reason == "" {
		t.Fatalf("stale scan: ready=%v reason=%q", ok, reason)
	}
	a.readyWindow = 10 * time.Minute
	if ok, _ := a.ready(); !ok {
		t.Fatal("a longer window should accept the same scan age")
	}
}
