package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The equal-or-nested rule must hold for the directories as resolved, not as
// written: a relative and an absolute spelling of one directory, or a symlink
// to another space's directory, are the same directory.
func TestSpaceDirsAreComparedAsResolvedPaths(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	target := t.TempDir()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	keys := "\nusers:\n  - name: u\n    keys:\n      - {name: k, sha256: " + strings.Repeat("a", 64) + ", spaces: [alpha]}\n"
	for _, tc := range []struct{ name, vault, yaml string }{
		{"relative vault dir vs absolute dir", "vault",
			"spaces:\n  - {name: alpha}\n  - {name: beta, dir: " + filepath.Join(wd, "vault", "alpha") + "}\n"},
		{"symlink to another space's dir", "/unused",
			"spaces:\n  - {name: alpha, dir: " + target + "}\n  - {name: beta, dir: " + link + "}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &Config{VaultDir: tc.vault, ConfigFile: "x", ScanInterval: 1, ExternalQuiet: 1}
			if _, err := base.Parse([]byte(tc.yaml + keys)); err == nil {
				t.Error("two spaces resolve to the same directory but the config was accepted")
			}
		})
	}
}
