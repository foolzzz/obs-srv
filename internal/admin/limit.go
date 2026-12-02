package admin

import (
	"net"
	"sync"
	"time"
)

// Admin auth failures from one address: failMax within failWindow block that
// address for blockFor. All loopback addresses (127.0.0.0/8, ::1) count as one
// address: any local user can pick the source address within 127.0.0.0/8, so a
// per-address budget on a loopback listener would be a fresh budget per guess.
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

// limitKey is the bucket of an address.
func limitKey(ip string) string {
	if p := net.ParseIP(ip); p != nil && p.IsLoopback() {
		return "loopback"
	}
	return ip
}

// blocked reports whether ip is blocked and for how long.
func (l *limiter) blocked(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[limitKey(ip)]; e != nil {
		if now := l.now(); now.Before(e.blockedUntil) {
			return e.blockedUntil.Sub(now), true
		}
	}
	return 0, false
}

// fail records a failure and reports whether it tripped the block. When the
// table is full a new address is not tracked (a bad bearer token is not a
// password guess: valid credentials pass regardless).
func (l *limiter) fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	key := limitKey(ip)
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxTracked {
			return false
		}
		e = &limitEntry{}
		l.entries[key] = e
	}
	return l.record(e, now)
}

// record adds a failure at now and starts the block when it is the failMax-th
// in the window.
func (l *limiter) record(e *limitEntry, now time.Time) bool {
	kept := e.failures[:0]
	for _, t := range e.failures {
		if t.After(now.Add(-failWindow)) {
			kept = append(kept, t)
		}
	}
	e.failures = append(kept, now)
	if len(e.failures) >= failMax {
		e.blockedUntil = now.Add(blockFor)
		return true
	}
	return false
}

// attempt is a password check that was counted before it ran.
type attempt struct {
	l       *limiter
	key     string
	at      time.Time
	tripped bool // this attempt was the one that started the block
}

// begin counts a password attempt BEFORE the (slow, guessable) check, so a
// burst of concurrent attempts cannot all pass the blocked test first. It
// refuses (ok=false) while the address is blocked, and fails closed when the
// table is full: an address that cannot be tracked is treated as blocked.
// A wrong password keeps the count (tripped says whether it started the
// block); a right one calls release.
func (l *limiter) begin(ip string) (a *attempt, wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	key := limitKey(ip)
	e := l.entries[key]
	if e != nil && now.Before(e.blockedUntil) {
		return nil, e.blockedUntil.Sub(now), false
	}
	if e == nil {
		if len(l.entries) >= maxTracked {
			return nil, blockFor, false
		}
		e = &limitEntry{}
		l.entries[key] = e
	}
	a = &attempt{l: l, key: key, at: now}
	a.tripped = l.record(e, now)
	return a, 0, true
}

// release gives the attempt back: the password was right (or was never
// checked).
func (a *attempt) release() {
	l := a.l
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[a.key]
	if e == nil {
		return
	}
	for i, t := range e.failures {
		if t.Equal(a.at) {
			e.failures = append(e.failures[:i], e.failures[i+1:]...)
			break
		}
	}
	if a.tripped {
		e.blockedUntil = time.Time{}
	}
	if len(e.failures) == 0 && !l.now().Before(e.blockedUntil) {
		delete(l.entries, a.key)
	}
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
