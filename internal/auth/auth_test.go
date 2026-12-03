package auth

import (
	"context"
	"testing"
	"time"
)

func TestRegistryVerify(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	r := NewRegistry([]Entry{
		{User: "alice", Key: "laptop", SHA256: HashToken("s3cret"), Vaults: []string{"b", "a"}},
		{User: "alice", Key: "old", SHA256: HashToken("old"), Vaults: []string{"a"}, Expires: &past},
		{User: "alice", Key: "soon", SHA256: HashToken("soon"), Vaults: []string{"a"}, Expires: &future},
		{User: "off", Key: "k", SHA256: HashToken("off"), Vaults: []string{"a"}, Disabled: true},
	})
	tests := []struct {
		token  string
		reason string // empty = accepted
	}{
		{"s3cret", ""},
		{"soon", ""},
		{"old", ReasonExpired},
		{"off", ReasonDisabled},
		{"", ReasonUnknown},
		{"s3cre", ReasonUnknown},
		{"S3CRET", ReasonUnknown},
	}
	for _, tc := range tests {
		p, err := r.Verify(tc.token, now)
		if tc.reason == "" {
			if err != nil || p.User != "alice" {
				t.Errorf("Verify(%q) = %+v, %v", tc.token, p, err)
			}
			continue
		}
		if got := FailureReason(err); err == nil || got != tc.reason {
			t.Errorf("Verify(%q) reason = %q (err %v), want %q", tc.token, got, err, tc.reason)
		}
	}
	p, _ := r.Verify("s3cret", now)
	if len(p.Vaults) != 2 || p.Vaults[0] != "a" || !p.Binds("b") || p.Binds("c") {
		t.Errorf("vaults = %v", p.Vaults)
	}
	if _, err := r.Lookup("alice", "laptop", now); err != nil {
		t.Errorf("Lookup: %v", err)
	}
	if _, err := r.Lookup("alice", "gone", now); FailureReason(err) != ReasonUnknown {
		t.Errorf("Lookup of a missing key: %v", err)
	}
}

func TestContext(t *testing.T) {
	ctx := WithCaller(context.Background(), Caller{Name: "x", Key: "k"})
	if c, ok := FromContext(ctx); !ok || c.Name != "x" || c.Key != "k" {
		t.Errorf("FromContext = %v, %v", c, ok)
	}
	if _, ok := FromContext(context.Background()); ok {
		t.Error("FromContext on empty ctx")
	}
	ctx = WithPrincipal(ctx, Principal{User: "x"})
	if p, ok := PrincipalFrom(ctx); !ok || p.User != "x" {
		t.Errorf("PrincipalFrom = %v, %v", p, ok)
	}
}

func TestWriteScope(t *testing.T) {
	scopes := map[string][]string{"a": {"notes"}, "b": {}}
	r := NewRegistry([]Entry{{User: "u", Key: "k", SHA256: HashToken("t"), Vaults: []string{"a", "b", "c"}, WriteSpaces: scopes}})
	scopes["a"][0] = "changed" // the registry must hold its own copy
	p, err := r.Verify("t", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		vault   string
		want    []string
		limited bool
	}{{"a", []string{"notes"}, true}, {"b", []string{}, true}, {"c", nil, false}} {
		got, limited := p.WriteScope(tc.vault)
		if limited != tc.limited || len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
			t.Errorf("WriteScope(%s) = %v, %v; want %v, %v", tc.vault, got, limited, tc.want, tc.limited)
		}
	}
	got, _ := p.WriteScope("a")
	got[0] = "x" // nor may a caller edit it through the result
	if again, _ := p.WriteScope("a"); again[0] != "notes" {
		t.Error("WriteScope leaks the stored slice")
	}
}

func TestWriteScopeContext(t *testing.T) {
	if _, limited := WriteScopeFrom(context.Background()); limited {
		t.Error("a plain context is limited")
	}
	s, limited := WriteScopeFrom(WithWriteScope(context.Background(), nil))
	if !limited || len(s) != 0 {
		t.Errorf("empty scope = %v, %v; want limited and empty", s, limited)
	}
}
