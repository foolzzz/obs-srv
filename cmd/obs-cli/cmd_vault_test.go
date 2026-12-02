package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestVaultSelection(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		env    map[string]string
		config string // entry vault; "" = none
		want   string
	}{
		{"none", nil, nil, "", ""},
		{"flag", []string{"--vault", "flag-sp"}, nil, "", "flag-sp"},
		{"flag after command", []string{"--vault=late"}, nil, "", "late"},
		{"env", nil, map[string]string{"OBS_VAULT": "env-sp"}, "", "env-sp"},
		{"config", nil, nil, "cfg-sp", "cfg-sp"},
		{"flag beats env and config", []string{"--vault", "flag-sp"}, map[string]string{"OBS_VAULT": "env-sp"}, "cfg-sp", "flag-sp"},
		{"env beats config", nil, map[string]string{"OBS_VAULT": "env-sp"}, "cfg-sp", "env-sp"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServer(t)
			home := t.TempDir()
			environ := map[string]string{}
			if tc.config != "" {
				// Connection comes from the config entry so its vault applies.
				writeConfig(t, home, "default: main\nprofiles:\n  main:\n    url: "+f.URL+"\n    token: cfg-token\n    vault: "+tc.config+"\n")
			} else {
				environ = connEnv(f)
			}
			for k, v := range tc.env {
				environ[k] = v
			}
			args := append([]string{"status"}, tc.args...)
			if r := runCLI(t, home, environ, "", args...); r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			got := f.last.Header.Get(api.HeaderVault)
			if got != tc.want {
				t.Errorf("%s header = %q, want %q", api.HeaderVault, got, tc.want)
			}
		})
	}
}

func TestInvalidVaultIsUsageError(t *testing.T) {
	f := newFakeServer(t)
	home := t.TempDir()
	writeConfig(t, home, "default: main\nprofiles:\n  main:\n    url: "+f.URL+"\n    token: t\n    vault: Bad_Name\n")
	cases := []struct {
		name    string
		environ map[string]string
		args    []string
	}{
		{"flag", connEnv(f), []string{"status", "--vault", "Bad Name"}},
		{"env", map[string]string{"OBS_URL": f.URL, "OBS_TOKEN": "t", "OBS_VAULT": "-x"}, []string{"status"}},
		{"config", nil, []string{"status"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.last = nil
			r := runCLI(t, home, tc.environ, "", tc.args...)
			if r.code != exitUsage {
				t.Errorf("exit = %d, want %d (stderr %q)", r.code, exitUsage, r.stderr)
			}
			if !strings.Contains(r.stderr, "invalid vault name") {
				t.Errorf("stderr = %q", r.stderr)
			}
			if f.last != nil {
				t.Error("a request was sent despite the invalid vault")
			}
		})
	}
}

func TestWhoami(t *testing.T) {
	f := newFakeServer(t)
	exp := "2027-06-30T00:00:00Z"
	f.responses[api.PathWhoami] = map[string]any{
		"user": "alice", "key": "laptop-agent", "expires": exp,
		"vaults": []any{
			map[string]any{"name": "default", "description": "General notes (fallback)"},
			map[string]any{"name": "recipes", "description": "Cooking"},
		},
	}
	home := t.TempDir()

	r := runCLI(t, home, connEnv(f), "", "whoami", "--vault", "recipes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if f.last.URL.Path != api.PathWhoami || f.last.Method != "GET" {
		t.Errorf("request = %s %s", f.last.Method, f.last.URL.Path)
	}
	if got := f.last.Header.Get(api.HeaderVault); got != "" {
		t.Errorf("whoami sent %s = %q", api.HeaderVault, got)
	}
	for _, want := range []string{"user:    alice", "key:     laptop-agent", "expires: 2027-06-30", "default  General notes (fallback)", "recipes  Cooking"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, r.stdout)
		}
	}

	r = runCLI(t, home, connEnv(f), "", "whoami", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	var got api.WhoamiResponse
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("bad json %q: %v", r.stdout, err)
	}
	if got.User != "alice" || len(got.Vaults) != 2 || got.Vaults[1].Name != "recipes" {
		t.Errorf("json = %+v", got)
	}

	if r := runCLI(t, home, connEnv(f), "", "whoami", "extra"); r.code != exitUsage {
		t.Errorf("extra arg exit = %d", r.code)
	}
}

func TestVaultRequiredRendering(t *testing.T) {
	f := newFakeServer(t)
	f.status = 400
	f.errBody = `{"error":{"code":"vault_required","message":"this key is bound to several vaults; name one","details":[{"name":"default","description":"General notes (fallback)"},{"name":"recipes","description":"Cooking"}]}}`
	r := runCLI(t, t.TempDir(), connEnv(f), "", "append", "a.md", "--text", "x", "-m", "r")
	if r.code != exitUsage {
		t.Errorf("exit = %d, want %d", r.code, exitUsage)
	}
	for _, want := range []string{
		"error: vault_required: this key is bound to several vaults; name one",
		"default  General notes (fallback)",
		"recipes  Cooking",
		"--vault",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "details:") {
		t.Errorf("raw details should not be printed:\n%s", r.stderr)
	}
}

func TestVaultInResults(t *testing.T) {
	f := newFakeServer(t)
	f.responses[api.PathSearch] = map[string]any{"total": 2, "hits": []any{
		map[string]any{"path": "a.md", "space": "notes", "score": 1.0, "vault": "recipes"},
		map[string]any{"path": "b.md", "space": "notes", "score": 0.5},
	}}
	f.responses[api.PathGrep] = map[string]any{"matches": []any{
		map[string]any{"path": "a.md", "line": 3, "text": "hit", "vault": "recipes"},
		map[string]any{"path": "b.md", "line": 1, "text": "other"},
	}}
	home := t.TempDir()

	r := runCLI(t, home, connEnv(f), "", "search", "x")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "vault=recipes") || strings.Contains(lines[1], "vault=") {
		t.Errorf("search output:\n%s", r.stdout)
	}

	r = runCLI(t, home, connEnv(f), "", "grep", "x")
	if !strings.Contains(r.stdout, "vault=recipes a.md:3: hit\n") || !strings.Contains(r.stdout, "\nb.md:1: other\n") {
		t.Errorf("grep output:\n%s", r.stdout)
	}
}
