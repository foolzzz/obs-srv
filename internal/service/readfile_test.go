package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestReadTextFile(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write := func(rel string, data []byte) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("data/recipes.csv", []byte("name,minutes\nsoup,30\n"))
	write("data/日本語.txt", []byte("味噌汁\n"))
	write("img/seed.png", []byte{0x89, 'P', 'N', 'G', 0, 1, 2})
	write("img/latin1.txt", []byte{0xe9, 0xe8, 'a'})
	write("data/big.txt", []byte(strings.Repeat("a", maxTextFileBytes+1)))
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(d *Deps) { d.Root = root })

	tests := []struct {
		name string
		path string
		want string
		code api.ErrorCode
	}{
		{"csv text", "data/recipes.csv", "name,minutes\nsoup,30\n", ""},
		{"utf-8 text", "data/日本語.txt", "味噌汁\n", ""},
		{"binary with NUL", "img/seed.png", "", api.CodeBadRequest},
		{"invalid utf-8", "img/latin1.txt", "", api.CodeBadRequest},
		{"too large", "data/big.txt", "", api.CodeTooLarge},
		{"missing", "data/none.txt", "", api.CodeNotFound},
		{"symlink out of the vault", "link/secret.txt", "", api.CodeForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.svc.readTextFile(tc.path)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
