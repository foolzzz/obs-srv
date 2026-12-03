package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// TestRunOneObsModeServesTheVaultCopy runs a task in obs mode against the real
// obs-srv. A stand-in agent asks the server for its status, and the test
// checks that the server serves the notes of the run's vault copy.
func TestRunOneObsModeServesTheVaultCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("builds obs-srv; skipped with -short")
	}
	for _, tool := range []string{"go", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is unavailable: %v", tool, err)
		}
	}
	work := t.TempDir()
	srvBin := filepath.Join(work, "obs-srv")
	if out, err := exec.Command("go", "build", "-o", srvBin, "github.com/foolzzz/obs-srv/cmd/obs-srv").CombinedOutput(); err != nil {
		t.Skipf("go build obs-srv failed: %v\n%s", err, out)
	}

	// The pristine vault: testdata/vault as a git repository.
	pristine := filepath.Join(work, "pristine")
	if err := copyVault(context.Background(), "../../testdata/vault", pristine); err != nil {
		t.Fatal(err)
	}
	gitInit(t, pristine)

	// A seed in the old config format with one caller, as --config documents.
	const token = "replay-test-token-0123456789abcdef"
	sum := sha256.Sum256([]byte(token))
	seed := filepath.Join(work, "config.yaml")
	if err := os.WriteFile(seed, []byte("callers:\n  - name: replay\n    token_sha256: \""+hex.EncodeToString(sum[:])+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(work, "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(work, "SKILL.md")
	if err := os.WriteFile(skill, []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}

	statusOut := filepath.Join(work, "status.json")
	claude, _ := writeFakeClaude(t, `curl -fsS -H "Authorization: Bearer $OBS_TOKEN" "$OBS_URL`+api.PathStatus+`" > '`+statusOut+`'`)
	o := Options{Vault: pristine, SrvBin: srvBin, CLIBin: filepath.Join(work, "obs-cli"), ConfigFile: seed, TokenFile: tokenFile,
		SkillFile: skill, ClaudeBin: claude, Model: "haiku", MaxTurns: 5, Timeout: time.Minute}
	res := RunOne(context.Background(), o, Task{ID: "s", Kind: "read", Prompt: "p"}, modeObs)
	if res.Error != "" {
		t.Fatalf("run failed: %+v", res)
	}
	raw, err := os.ReadFile(statusOut)
	if err != nil {
		t.Fatalf("the stand-in agent could not reach the server: %v", err)
	}
	var st api.StatusResponse
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("status %q: %v", raw, err)
	}
	if st.Notes == 0 || st.Vault != "default" {
		t.Fatalf("server does not serve the vault copy as vault default: %+v", st)
	}
}
