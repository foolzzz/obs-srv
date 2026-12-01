package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

func TestGenTokenPrintsTokenAndMatchingHash(t *testing.T) {
	var out bytes.Buffer
	if err := run("gen-token", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`^token:  ([A-Za-z0-9_-]{43})\nsha256: ([0-9a-f]{64})\n$`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("unexpected output %q", out.String())
	}
	sum := sha256.Sum256([]byte(m[1]))
	if hex.EncodeToString(sum[:]) != m[2] {
		t.Error("printed hash does not match the printed token")
	}
	var again bytes.Buffer
	_ = run("gen-token", strings.NewReader(""), &again)
	if again.String() == out.String() {
		t.Error("two tokens are identical")
	}
}

func TestHashTokenReadsStdin(t *testing.T) {
	tests := []struct {
		name, in, want string
		wantErr        bool
	}{
		{"plain", "secret", "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b", false},
		{"trailing newline is ignored", "secret\n", "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b", false},
		{"empty input", "\n", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run("hash-token", strings.NewReader(tc.in), &out)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if got := strings.TrimSpace(out.String()); got != tc.want {
				t.Errorf("hash = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVersionAndUnknownCommand(t *testing.T) {
	var out bytes.Buffer
	if err := run("version", nil, &out); err != nil || strings.TrimSpace(out.String()) != "dev" {
		t.Errorf("version = %q, %v", out.String(), err)
	}
	if err := run("frobnicate", nil, &out); err == nil {
		t.Error("unknown command accepted")
	}
}
