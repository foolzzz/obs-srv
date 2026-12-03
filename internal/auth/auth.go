// Package auth carries the authenticated identity through request contexts and
// verifies bearer tokens against configured SHA-256 hashes.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"
)

// Caller is the identity the service layer sees. Name is the user, which
// becomes the git commit author; Key is the key the request authenticated
// with, which becomes the commit's email local part.
type Caller struct {
	Name string
	Key  string
}

type ctxKey struct{}

// WithCaller returns a context carrying c.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// FromContext returns the caller stored in ctx.
func FromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(ctxKey{}).(Caller)
	return c, ok
}

// HashToken returns the lowercase hex SHA-256 of a token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// KeyPrefix starts every generated API key and admin key.
const KeyPrefix = "obs_"

// NewKey generates a key: KeyPrefix plus the base64url encoding of 32 random
// bytes. It returns the key and its SHA-256 (the only thing stored). The key
// is high entropy, so a fast hash is enough.
func NewKey() (key, sha256hex string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	key = KeyPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	return key, HashToken(key), nil
}

// Failure reasons, used as the obs_auth_failures_total label and in logs.
// Callers never see them: every failure looks the same from outside.
const (
	ReasonUnknown  = "unknown"
	ReasonExpired  = "expired"
	ReasonDisabled = "disabled"
)

// Failure is why a token or key was refused.
type Failure struct{ Reason string }

func (f *Failure) Error() string { return "authentication failed: " + f.Reason }

// Entry is one key as the registry stores it.
type Entry struct {
	User, Key string
	SHA256    string // lowercase hex
	Vaults    []string
	Expires   *time.Time
	Disabled  bool // the owning user is disabled
	// WriteSpaces limits the spaces the key may write, per vault. A vault that
	// is absent is unrestricted; an empty list is read-only.
	WriteSpaces map[string][]string
}

// Principal is an authenticated key with its bindings as of the lookup.
type Principal struct {
	User, Key string
	Vaults    []string // bound vaults, sorted
	Expires   *time.Time
	// WriteSpaces is Entry.WriteSpaces; use WriteScope to read it.
	WriteSpaces map[string][]string
}

// WriteScope returns the spaces the key may write in vault. limited is false
// when the key has no limit there; an empty list with limited true means
// read-only.
func (p Principal) WriteScope(vault string) (spaces []string, limited bool) {
	s, ok := p.WriteSpaces[vault]
	if !ok {
		return nil, false
	}
	return append([]string{}, s...), true
}

// Caller converts p to the identity the service layer uses.
func (p Principal) Caller() Caller { return Caller{Name: p.User, Key: p.Key} }

// Binds reports whether the key is bound to vault.
func (p Principal) Binds(vault string) bool {
	i := sort.SearchStrings(p.Vaults, vault)
	return i < len(p.Vaults) && p.Vaults[i] == vault
}

// Registry is an immutable set of keys.
type Registry struct {
	entries []Entry
	byID    map[[2]string]int
}

// NewRegistry builds a Registry from entries.
func NewRegistry(entries []Entry) *Registry {
	r := &Registry{entries: make([]Entry, len(entries)), byID: make(map[[2]string]int, len(entries))}
	for i, e := range entries {
		e.SHA256 = strings.ToLower(e.SHA256)
		e.Vaults = append([]string(nil), e.Vaults...)
		sort.Strings(e.Vaults)
		e.WriteSpaces = copyScopes(e.WriteSpaces)
		r.entries[i] = e
		r.byID[[2]string{e.User, e.Key}] = i
	}
	return r
}

// Verify checks a presented token. The comparison against every configured
// hash is constant time and never stops early. The error is a *Failure.
func (r *Registry) Verify(token string, now time.Time) (Principal, error) {
	if token == "" {
		return Principal{}, &Failure{Reason: ReasonUnknown}
	}
	h := []byte(HashToken(token))
	found := -1
	for i := range r.entries {
		if subtle.ConstantTimeCompare([]byte(r.entries[i].SHA256), h) == 1 {
			found = i
		}
	}
	if found < 0 {
		return Principal{}, &Failure{Reason: ReasonUnknown}
	}
	return r.principal(r.entries[found], now)
}

// Lookup re-evaluates a key that authenticated earlier (an MCP session)
// against this registry: revoked, expired or disabled keys fail.
func (r *Registry) Lookup(user, key string, now time.Time) (Principal, error) {
	i, ok := r.byID[[2]string{user, key}]
	if !ok {
		return Principal{}, &Failure{Reason: ReasonUnknown}
	}
	return r.principal(r.entries[i], now)
}

func (r *Registry) principal(e Entry, now time.Time) (Principal, error) {
	switch {
	case e.Disabled:
		return Principal{}, &Failure{Reason: ReasonDisabled}
	case e.Expires != nil && !now.Before(*e.Expires):
		return Principal{}, &Failure{Reason: ReasonExpired}
	}
	return Principal{User: e.User, Key: e.Key, Vaults: e.Vaults, Expires: e.Expires, WriteSpaces: copyScopes(e.WriteSpaces)}, nil
}

func copyScopes(m map[string][]string) map[string][]string {
	if m == nil {
		return nil
	}
	out := make(map[string][]string, len(m))
	for v, s := range m {
		out[v] = append([]string{}, s...)
	}
	return out
}

// FailureReason extracts the reason from err, defaulting to unknown.
func FailureReason(err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Reason
	}
	return ReasonUnknown
}

type principalKey struct{}

// WithPrincipal returns a context carrying p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the principal stored in ctx.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

type scopeKey struct{}

// WithWriteScope returns a context limiting the spaces a write may touch to
// spaces (empty = no write at all).
func WithWriteScope(ctx context.Context, spaces []string) context.Context {
	return context.WithValue(ctx, scopeKey{}, append([]string{}, spaces...))
}

// WriteScopeFrom returns the write scope in ctx; limited is false when none is
// set.
func WriteScopeFrom(ctx context.Context) (spaces []string, limited bool) {
	spaces, limited = ctx.Value(scopeKey{}).([]string)
	return spaces, limited
}
