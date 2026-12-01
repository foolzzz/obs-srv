// Package auth carries the authenticated caller through request contexts and
// verifies bearer tokens against configured SHA-256 hashes.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"
)

// Caller is an authenticated client. Name is used as the git commit author.
type Caller struct {
	Name string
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

// Verifier maps token hashes to callers.
type Verifier struct {
	byHash map[string]Caller
}

// NewVerifier builds a Verifier from name -> sha256 hex pairs.
func NewVerifier(hashes map[string]string) *Verifier {
	v := &Verifier{byHash: map[string]Caller{}}
	for name, h := range hashes {
		v.byHash[strings.ToLower(h)] = Caller{Name: name}
	}
	return v
}

// Verify returns the caller for a presented token. The comparison is constant
// time per configured hash.
func (v *Verifier) Verify(token string) (Caller, bool) {
	if token == "" {
		return Caller{}, false
	}
	h := HashToken(token)
	var found Caller
	ok := false
	for known, c := range v.byHash {
		if subtle.ConstantTimeCompare([]byte(known), []byte(h)) == 1 {
			found, ok = c, true
		}
	}
	return found, ok
}
