package main

import (
	"context"
	"errors"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

const maxErrorSamples = 5

// recorder collects per-operation latency samples from concurrent workers.
type recorder struct {
	mu         sync.Mutex
	ops        map[string]*opData
	errSamples []string
}

type opData struct {
	lat       []time.Duration // successful requests only
	errors    int
	conflicts int
}

func newRecorder() *recorder { return &recorder{ops: map[string]*opData{}} }

func (r *recorder) data(op string) *opData {
	d := r.ops[op]
	if d == nil {
		d = &opData{}
		r.ops[op] = d
	}
	return d
}

// observe classifies one finished request. Failures caused by the phase
// context ending (deadline or Ctrl-C) are dropped: they say nothing about the
// server.
func (r *recorder) observe(ctx context.Context, op string, d time.Duration, err error) {
	if err != nil && ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	od := r.data(op)
	switch {
	case err == nil:
		od.lat = append(od.lat, d)
	case api.IsCode(err, api.CodeConflict):
		od.conflicts++
	default:
		od.errors++
		if len(r.errSamples) < maxErrorSamples {
			msg := op + ": " + err.Error()
			dup := false
			for _, s := range r.errSamples {
				if s == msg {
					dup = true
					break
				}
			}
			if !dup {
				r.errSamples = append(r.errSamples, msg)
			}
		}
	}
}

// percentile returns the nearest-rank percentile (p in [0,100]) of an already
// sorted slice; 0 for an empty slice.
func percentile(sorted []time.Duration, p float64) time.Duration {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(n)))
	if rank < 1 {
		rank = 1
	}
	if rank > n {
		rank = n
	}
	return sorted[rank-1]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// summarize turns the collected samples into report rows in the given order.
func (r *recorder) summarize(order []string, elapsed time.Duration) PhaseReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	pr := PhaseReport{DurationS: elapsed.Seconds(), ErrorSamples: append([]string(nil), r.errSamples...)}
	total := 0
	for _, name := range order {
		od := r.ops[name]
		if od == nil {
			continue
		}
		lat := append([]time.Duration(nil), od.lat...)
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		count := len(lat) + od.errors + od.conflicts
		row := OpReport{Name: name, Count: count, Errors: od.errors, Conflicts: od.conflicts}
		if elapsed > 0 {
			row.QPS = float64(count) / elapsed.Seconds()
		}
		if len(lat) > 0 {
			row.P50, row.P90, row.P99 = ms(percentile(lat, 50)), ms(percentile(lat, 90)), ms(percentile(lat, 99))
			row.Max = ms(lat[len(lat)-1])
		}
		total += count
		pr.Ops = append(pr.Ops, row)
	}
	if elapsed > 0 {
		pr.OverallQPS = float64(total) / elapsed.Seconds()
	}
	return pr
}

var errNoSuchNote = errors.New("no notes available")
