package main

import (
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestAdminKeyScopeCLI(t *testing.T) {
	srv, _ := adminServer(t)
	home := t.TempDir()
	envs := map[string]string{"OBS_ADMIN_URL": srv.URL, "OBS_ADMIN_KEY": cliAdminToken}
	cli := func(args ...string) result { return runCLI(t, home, envs, "", args...) }
	ok := func(args ...string) string {
		t.Helper()
		r := cli(args...)
		if r.code != 0 {
			t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, r.code, r.stdout, r.stderr)
		}
		return r.stdout
	}
	ok("admin", "space", "add", "--vault", "notes", "docs", "--prefix", "docs/")
	scope := []string{"admin", "key", "scope", "--user", "alice", "--name", "laptop", "--vault", "notes"}
	with := func(extra ...string) []string { return append(append([]string{}, scope...), extra...) }

	// Exactly one of the three forms.
	for name, args := range map[string][]string{
		"none":              with(),
		"write and any":     with("--write", "docs", "--any"),
		"write and ro":      with("--write", "docs", "--read-only"),
		"read-only and any": with("--read-only", "--any"),
		"no vault":          {"admin", "key", "scope", "--user", "alice", "--name", "laptop", "--any"},
	} {
		if r := cli(args...); r.code != exitUsage {
			t.Errorf("%s: exit %d, want usage error (stderr %q)", name, r.code, r.stderr)
		}
	}
	if r := cli(with("--write", "nope")...); r.code == 0 {
		t.Errorf("an unknown space was accepted: %s", r.stdout)
	}

	if out := ok(with("--write", "docs")...); !strings.Contains(out, "notes (write: docs)") {
		t.Errorf("scope --write = %q", out)
	}
	if out := ok("admin", "key", "list"); !strings.Contains(out, "notes (write: docs)") {
		t.Errorf("key list = %q", out)
	}
	if out := ok("--json", "admin", "key", "list"); !strings.Contains(out, `"write_spaces"`) || !strings.Contains(out, `"docs"`) {
		t.Errorf("key list --json = %q", out)
	}
	if out := ok(with("--read-only")...); !strings.Contains(out, "notes (read-only)") {
		t.Errorf("scope --read-only = %q", out)
	}
	if out := ok(with("--any")...); strings.Contains(out, "(") || !strings.Contains(out, "vaults notes") {
		t.Errorf("scope --any = %q", out)
	}
	if out := ok("admin", "key", "list"); strings.Contains(out, "write:") || strings.Contains(out, "read-only") {
		t.Errorf("key list after --any = %q", out)
	}

	// key add takes the same limits.
	ok("admin", "user", "add", "bot")
	if out := ok("admin", "key", "add", "--user", "bot", "--name", "w", "--vault", "notes", "--write", "docs"); !strings.Contains(out, "notes (write: docs)") {
		t.Errorf("key add --write = %q", out)
	}
	if out := ok("admin", "key", "add", "--user", "bot", "--name", "r", "--vault", "notes", "--read-only"); !strings.Contains(out, "notes (read-only)") {
		t.Errorf("key add --read-only = %q", out)
	}
	if r := cli("admin", "key", "add", "--user", "bot", "--name", "x", "--vault", "notes", "--write", "docs", "--read-only"); r.code != exitUsage {
		t.Errorf("key add with both: exit %d", r.code)
	}
}

func TestFormatWhoamiShowsWriteScope(t *testing.T) {
	none, docs := []string{}, []string{"docs", "inbox"}
	got := formatWhoami(api.WhoamiResponse{User: "u", Key: "k", Vaults: []api.VaultGrant{
		{Name: "a"}, {Name: "b", WriteSpaces: &none}, {Name: "c", WriteSpaces: &docs},
	}})
	for _, want := range []string{"  a\n  b\n    write: none (read-only)\n", "  c\n    write: docs, inbox\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("whoami lacks %q:\n%s", want, got)
		}
	}
}
