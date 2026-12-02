package admin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// An audit event is an empty commit: it must not take along anything an
// operator staged by hand in the config repository.
func TestAuditEventCommitsNothingStaged(t *testing.T) {
	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(cfgFile, []byte("vaults: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hist := NewHistory(cfgFile)
	ctx := context.Background()
	if err := hist.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "notes.txt"), []byte("operator scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, cfgDir, "add", "notes.txt")
	if err := hist.RecordEvent(ctx, "root", "vault.backup", "alpha", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if files := strings.TrimSpace(gitIn(t, cfgDir, "show", "--name-only", "--format=", "HEAD")); files != "" {
		t.Errorf("the audit commit also committed: %s", files)
	}
	if staged := strings.TrimSpace(gitIn(t, cfgDir, "diff", "--cached", "--name-only")); staged != "notes.txt" {
		t.Errorf("the operator's staged file should stay staged, got %q", staged)
	}
}
