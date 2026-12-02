package admin

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"sync"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
)

// SessionPrefix starts every admin session token. Session tokens are not
// stored anywhere but in the memory of the running server (as their SHA-256),
// and a restart ends them all.
const (
	SessionPrefix = "obsadm_"
	sessionTTL    = 12 * time.Hour
)

// session is one logged-in admin account. pwHash is the account's password
// hash at login: when the stored hash differs (a local reset, or a change
// that did not come from this session) the session is no longer valid.
type session struct {
	name    string
	pwHash  string
	pending string // the hash of a password change in flight, also accepted
	expires time.Time
}

type sessions struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]*session // by auth.HashToken(token)
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, m: map[string]*session{}}
}

// create starts a session for name and returns its token.
func (s *sessions) create(name, pwHash string) (token string, exp time.Time, err error) {
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", time.Time{}, err
	}
	token = SessionPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	exp = s.now().Add(sessionTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	s.m[auth.HashToken(token)] = &session{name: name, pwHash: pwHash, expires: exp}
	return token, exp, nil
}

// lookup returns the live session of token. A token that is not a session
// token, unknown or expired yields ok=false.
func (s *sessions) lookup(token string) (key string, sess session, ok bool) {
	if !strings.HasPrefix(token, SessionPrefix) {
		return "", session{}, false
	}
	key = auth.HashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.m[key]
	if e == nil {
		return "", session{}, false
	}
	if !s.now().Before(e.expires) {
		delete(s.m, key)
		return "", session{}, false
	}
	return key, *e, true
}

// setPending marks the hash of a password change that is about to be applied,
// so the current session stays valid while the new hash goes live.
func (s *sessions) setPending(key, hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[key]; e != nil {
		e.pending = hash
	}
}

// rekey ends the change started with setPending: on success the session
// follows the new hash and the account's other sessions end.
func (s *sessions) rekey(key, name, hash string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[key]; e != nil {
		e.pending = ""
		if ok {
			e.pwHash = hash
		}
	}
	if !ok {
		return
	}
	for k, e := range s.m {
		if e.name == name && k != key {
			delete(s.m, k)
		}
	}
}

func (s *sessions) sweepLocked() {
	now := s.now()
	for k, e := range s.m {
		if !now.Before(e.expires) {
			delete(s.m, k)
		}
	}
}

func (s *sessions) drop(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
}
