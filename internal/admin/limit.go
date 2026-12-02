package admin

import (
	"sync"
	"time"
)

// Admin auth failures from one address: failMax within failWindow block that
// address for blockFor.
const (
	failMax    = 3
	failWindow = time.Minute
	blockFor   = 5 * time.Minute
	maxTracked = 1000
)

type limiter struct {
	now       func() time.Time
	mu        sync.Mutex
	entries   map[string]*limitEntry
	lastSweep time.Time
}

type limitEntry struct {
	failures     []time.Time
	blockedUntil time.Time
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, entries: map[string]*limitEntry{}, lastSweep: now()}
}

// blocked reports whether ip is blocked and for how long.
func (l *limiter) blocked(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[ip]; e != nil {
		if now := l.now(); now.Before(e.blockedUntil) {
			return e.blockedUntil.Sub(now), true
		}
	}
	return 0, false
}

// fail records a failure and reports whether it tripped the block.
func (l *limiter) fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	e := l.entries[ip]
	if e == nil {
		if len(l.entries) >= maxTracked {
			return false
		}
		e = &limitEntry{}
		l.entries[ip] = e
	}
	kept := e.failures[:0]
	for _, t := range e.failures {
		if t.After(now.Add(-failWindow)) {
			kept = append(kept, t)
		}
	}
	e.failures = append(kept, now)
	if len(e.failures) >= failMax {
		e.blockedUntil = now.Add(blockFor)
		e.failures = e.failures[:0]
		return true
	}
	return false
}

func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < failWindow {
		return
	}
	l.lastSweep = now
	for ip, e := range l.entries {
		if now.Before(e.blockedUntil) {
			continue
		}
		if n := len(e.failures); n == 0 || !e.failures[n-1].After(now.Add(-failWindow)) {
			delete(l.entries, ip)
		}
	}
}
