package auth

import (
	"context"
	"testing"
)

func TestVerifier(t *testing.T) {
	v := NewVerifier(map[string]string{"claude-code": HashToken("s3cret"), "looper": HashToken("other")})
	if c, ok := v.Verify("s3cret"); !ok || c.Name != "claude-code" {
		t.Errorf("Verify(s3cret) = %v, %v", c, ok)
	}
	for _, bad := range []string{"", "s3cre", "S3CRET"} {
		if _, ok := v.Verify(bad); ok {
			t.Errorf("Verify(%q) accepted", bad)
		}
	}
	ctx := WithCaller(context.Background(), Caller{Name: "x"})
	if c, ok := FromContext(ctx); !ok || c.Name != "x" {
		t.Errorf("FromContext = %v, %v", c, ok)
	}
	if _, ok := FromContext(context.Background()); ok {
		t.Error("FromContext on empty ctx")
	}
}
