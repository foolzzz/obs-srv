package main

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// Write-side operation names, in report order.
var writeOps = []string{"append", "edit", "visibility"}

const (
	visibilityTimeout = 5 * time.Second
	visibilityPoll    = time.Millisecond
	benchReason       = "bench: write load"
)

// writeWorker is one write-load goroutine. It only ever edits lines it
// appended itself, so conflicts come from sha races on shared notes, never
// from a missing "old" text.
type writeWorker struct {
	id    int
	c     *api.Client
	rec   *recorder
	rng   *rand.Rand
	paths []string
	n     int
	lines map[string]string // path -> last line this worker wrote there
}

func (w *writeWorker) nextLine(suffix string) string {
	w.n++
	return fmt.Sprintf("bench %d %d %d%s", w.id, w.n, time.Now().UnixNano(), suffix)
}

func (w *writeWorker) loop(ctx context.Context) {
	for ctx.Err() == nil {
		path := pickOf(w.rng, w.paths)
		if w.rng.Intn(2) == 0 {
			w.doAppend(ctx, path)
		} else {
			w.doEdit(ctx, path)
		}
	}
}

// doAppend reports whether the append succeeded.
func (w *writeWorker) doAppend(ctx context.Context, path string) bool {
	line := w.nextLine("")
	t0 := time.Now()
	resp, err := w.c.Apply(ctx, api.ApplyRequest{
		Ops:    []api.Op{{Op: api.OpAppend, Path: path, Text: line}},
		Reason: benchReason,
	})
	w.rec.observe(ctx, "append", time.Since(t0), err)
	if err != nil || len(resp.Results) == 0 {
		return false
	}
	w.lines[path] = line
	w.checkVisible(ctx, path, resp.Results[0].SHA256, line)
	return true
}

// doEdit rewrites the line this worker last wrote in the note (appending one
// first when there is none). A conflict is retried once after re-reading.
func (w *writeWorker) doEdit(ctx context.Context, path string) {
	if _, ok := w.lines[path]; !ok && !w.doAppend(ctx, path) {
		return
	}
	for attempt := 0; attempt < 2 && ctx.Err() == nil; attempt++ {
		rd, err := w.c.Read(ctx, api.ReadRequest{Paths: []string{path}})
		if err != nil || len(rd.Results) == 0 {
			if ctx.Err() == nil {
				w.rec.observe(ctx, "edit", 0, fmt.Errorf("read before edit: %v", err))
			}
			return
		}
		cur := rd.Results[0]
		old := w.lines[path]
		newLine := w.nextLine(" edited")
		sha := cur.SHA256
		t0 := time.Now()
		resp, err := w.c.Apply(ctx, api.ApplyRequest{
			Ops:    []api.Op{{Op: api.OpEdit, Path: path, SHA256: &sha, Old: old, New: newLine}},
			Reason: benchReason,
		})
		w.rec.observe(ctx, "edit", time.Since(t0), err)
		if err == nil {
			w.lines[path] = newLine
			if len(resp.Results) > 0 {
				w.checkVisible(ctx, path, resp.Results[0].SHA256, newLine)
			}
			return
		}
		if !api.IsCode(err, api.CodeConflict) {
			delete(w.lines, path) // e.g. the line is no longer there; append a fresh one next time
			return
		}
	}
}

// checkVisible polls Read until the write is observable, either by the new
// sha or, when other workers raced on the same note, by our line being present.
func (w *writeWorker) checkVisible(ctx context.Context, path, sha, marker string) {
	t0 := time.Now()
	for ctx.Err() == nil {
		rd, err := w.c.Read(ctx, api.ReadRequest{Paths: []string{path}})
		if err == nil && len(rd.Results) > 0 &&
			(rd.Results[0].SHA256 == sha || strings.Contains(rd.Results[0].Content, marker)) {
			w.rec.observe(ctx, "visibility", time.Since(t0), nil)
			return
		}
		if err != nil {
			w.rec.observe(ctx, "visibility", 0, err)
			return
		}
		if time.Since(t0) > visibilityTimeout {
			w.rec.observe(ctx, "visibility", 0, fmt.Errorf("write not visible after %s", visibilityTimeout))
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(visibilityPoll):
		}
	}
}

// listWritable returns note paths under one space of the write instance.
func listWritable(ctx context.Context, c *api.Client, space string) ([]string, error) {
	resp, err := c.Ls(ctx, api.LsRequest{Spaces: []string{space}})
	if err != nil {
		return nil, fmt.Errorf("list notes in space %q: %w", space, err)
	}
	var out []string
	for _, e := range resp.Entries {
		if e.IsNote && !e.Untrusted {
			out = append(out, e.Path)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("space %q has no notes to write to", space)
	}
	return out, nil
}

// runWriteLoad runs n write workers until ctx ends.
func runWriteLoad(ctx context.Context, c *api.Client, paths []string, n int, seed int64) PhaseReport {
	rec := newRecorder()
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := &writeWorker{id: i, c: c, rec: rec, rng: rand.New(rand.NewSource(seed + int64(i))),
				paths: paths, lines: map[string]string{}}
			w.loop(ctx)
		}(i)
	}
	wg.Wait()
	pr := rec.summarize(writeOps, time.Since(start))
	pr.Concurrency = n
	return pr
}
