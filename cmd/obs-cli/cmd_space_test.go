package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestSpaceSelection(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		env    map[string]string
		config string // entry space; "" = none
		want   string
	}{
		{"none", nil, nil, "", ""},
		{"flag", []string{"--space", "flag-sp"}, nil, "", "flag-sp"},
		{"flag after command", []string{"--space=late"}, nil, "", "late"},
		{"env", nil, map[string]string{"OBS_SPACE": "env-sp"}, "", "env-sp"},
		{"config", nil, nil, "cfg-sp", "cfg-sp"},
		{"flag beats env and config", []string{"--space", "flag-sp"}, map[string]string{"OBS_SPACE": "env-sp"}, "cfg-sp", "flag-sp"},
		{"env beats config", nil, map[string]string{"OBS_SPACE": "env-sp"}, "cfg-sp", "env-sp"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServer(t)
			home := t.TempDir()
			environ := map[string]string{}
			if tc.config != "" {
				// Connection comes from the config entry so its space applies.
				writeConfig(t, home, "default: main\nvaults:\n  main:\n    url: "+f.URL+"\n    token: cfg-token\n    space: "+tc.config+"\n")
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
			got := f.last.Header.Get(api.HeaderSpace)
			if got != tc.want {
				t.Errorf("%s header = %q, want %q", api.HeaderSpace, got, tc.want)
			}
		})
	}
}

func TestInvalidSpaceIsUsageError(t *testing.T) {
	f := newFakeServer(t)
	home := t.TempDir()
	writeConfig(t, home, "default: main\nvaults:\n  main:\n    url: "+f.URL+"\n    token: t\n    space: Bad_Name\n")
	cases := []struct {
		name    string
		environ map[string]string
		args    []string
	}{
		{"flag", connEnv(f), []string{"status", "--space", "Bad Name"}},
		{"env", map[string]string{"OBS_URL": f.URL, "OBS_TOKEN": "t", "OBS_SPACE": "-x"}, []string{"status"}},
		{"config", nil, []string{"status"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.last = nil
			r := runCLI(t, home, tc.environ, "", tc.args...)
			if r.code != exitUsage {
				t.Errorf("exit = %d, want %d (stderr %q)", r.code, exitUsage, r.stderr)
			}
			if !strings.Contains(r.stderr, "invalid space name") {
				t.Errorf("stderr = %q", r.stderr)
			}
			if f.last != nil {
				t.Error("a request was sent despite the invalid space")
			}
		})
	}
}

func TestWhoami(t *testing.T) {
	f := newFakeServer(t)
	exp := "2027-06-30T00:00:00Z"
	f.responses[api.PathWhoami] = map[string]any{
		"user": "alice", "key": "laptop-agent", "expires": exp,
		"spaces": []any{
			map[string]any{"name": "default", "description": "General notes (fallback)"},
			map[string]any{"name": "recipes", "description": "Cooking"},
		},
	}
	home := t.TempDir()

	r := runCLI(t, home, connEnv(f), "", "whoami", "--space", "recipes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if f.last.URL.Path != api.PathWhoami || f.last.Method != "GET" {
		t.Errorf("request = %s %s", f.last.Method, f.last.URL.Path)
	}
	if got := f.last.Header.Get(api.HeaderSpace); got != "" {
		t.Errorf("whoami sent %s = %q", api.HeaderSpace, got)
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
	if got.User != "alice" || len(got.Spaces) != 2 || got.Spaces[1].Name != "recipes" {
		t.Errorf("json = %+v", got)
	}

	if r := runCLI(t, home, connEnv(f), "", "whoami", "extra"); r.code != exitUsage {
		t.Errorf("extra arg exit = %d", r.code)
	}
}

func TestSpaceRequiredRendering(t *testing.T) {
	f := newFakeServer(t)
	f.status = 400
	f.errBody = `{"error":{"code":"space_required","message":"this key is bound to several spaces; name one","details":[{"name":"default","description":"General notes (fallback)"},{"name":"recipes","description":"Cooking"}]}}`
	r := runCLI(t, t.TempDir(), connEnv(f), "", "append", "a.md", "--text", "x", "-m", "r")
	if r.code != exitUsage {
		t.Errorf("exit = %d, want %d", r.code, exitUsage)
	}
	for _, want := range []string{
		"error: space_required: this key is bound to several spaces; name one",
		"default  General notes (fallback)",
		"recipes  Cooking",
		"--space",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "details:") {
		t.Errorf("raw details should not be printed:\n%s", r.stderr)
	}
}

func TestSpaceInResults(t *testing.T) {
	f := newFakeServer(t)
	f.responses[api.PathSearch] = map[string]any{"total": 2, "hits": []any{
		map[string]any{"path": "a.md", "zone": "notes", "score": 1.0, "space": "recipes"},
		map[string]any{"path": "b.md", "zone": "notes", "score": 0.5},
	}}
	f.responses[api.PathGrep] = map[string]any{"matches": []any{
		map[string]any{"path": "a.md", "line": 3, "text": "hit", "space": "recipes"},
		map[string]any{"path": "b.md", "line": 1, "text": "other"},
	}}
	home := t.TempDir()

	r := runCLI(t, home, connEnv(f), "", "search", "x")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "space=recipes") || strings.Contains(lines[1], "space=") {
		t.Errorf("search output:\n%s", r.stdout)
	}

	r = runCLI(t, home, connEnv(f), "", "grep", "x")
	if !strings.Contains(r.stdout, "space=recipes a.md:3: hit\n") || !strings.Contains(r.stdout, "\nb.md:1: other\n") {
		t.Errorf("grep output:\n%s", r.stdout)
	}
}
