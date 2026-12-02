package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestParityCommandRequests(t *testing.T) {
	tests := []struct {
		name string
		args []string
		path string
		want map[string]any
	}{
		{"outline", []string{"outline", "[[note]]", "--from", "a.md"}, api.PathOutline, map[string]any{"path": "[[note]]", "from": "a.md"}},
		{"aliases", []string{"aliases", "--space", "mine", "--space", "inbox"}, api.PathAliases, map[string]any{"spaces": []any{"mine", "inbox"}}},
		{"orphans", []string{"orphans"}, api.PathOrphans, map[string]any{}},
		{"orphans all", []string{"orphans", "--all", "--space", "mine"}, api.PathOrphans, map[string]any{"all": true, "spaces": []any{"mine"}}},
		{"deadends all", []string{"deadends", "--all"}, api.PathDeadends, map[string]any{"all": true}},
		{"folders prefix", []string{"folders", "notes/", "--space", "mine"}, api.PathFolders, map[string]any{"prefix": "notes/", "spaces": []any{"mine"}}},
		{"folders none", []string{"folders"}, api.PathFolders, map[string]any{}},
		{"properties name", []string{"properties", "--name", "kind"}, api.PathProperties, map[string]any{"name": "kind"}},
		{"tasks todo", []string{"tasks", "--todo", "--glob", "a/**", "--limit", "7", "--space", "mine"}, api.PathTasks, map[string]any{"status": "todo", "path_glob": "a/**", "limit": float64(7), "spaces": []any{"mine"}}},
		{"tasks done", []string{"tasks", "--done"}, api.PathTasks, map[string]any{"status": "done"}},
		{"tasks all", []string{"tasks"}, api.PathTasks, map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			if f.last.URL.Path != tt.path {
				t.Errorf("path = %s, want %s", f.last.URL.Path, tt.path)
			}
			got := f.body(t)
			if got == nil {
				got = map[string]any{}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("body = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParityCommandOutput(t *testing.T) {
	tests := []struct {
		name string
		args []string
		path string
		resp any
		want string
	}{
		{"outline", []string{"outline", "a.md"}, api.PathOutline,
			api.OutlineResponse{Path: "a.md", Headings: []api.Heading{{Level: 1, Text: "Top", Line: 1}, {Level: 3, Text: "Deep", Line: 9}}},
			"1: # Top\n9: ### Deep\n"},
		{"aliases", []string{"aliases"}, api.PathAliases,
			api.AliasesResponse{Aliases: []api.AliasEntry{{Alias: "Dirt", Path: "topic/soil.md"}}}, "Dirt\ttopic/soil.md\n"},
		{"orphans", []string{"orphans"}, api.PathOrphans, api.PathsResponse{Paths: []string{"a.md", "b.md"}}, "a.md\nb.md\n"},
		{"deadends empty", []string{"deadends"}, api.PathDeadends, api.PathsResponse{Paths: []string{}}, ""},
		{"folders", []string{"folders"}, api.PathFolders,
			api.FoldersResponse{Folders: []api.FolderInfo{{Path: "a", Files: 3, Notes: 2}}}, "a\tfiles=3\tnotes=2\n"},
		{"properties with values", []string{"properties", "--name", "kind"}, api.PathProperties,
			api.PropertiesResponse{
				Properties: []api.PropertyInfo{{Name: "kind", Count: 2, Types: []string{"text"}}},
				Values:     []api.PropertyValue{{Path: "a.md", Value: "trip"}, {Path: "b.md", Value: []any{"x", 1}}},
			}, "kind\t2\ttext\n\na.md: \"trip\"\nb.md: [\"x\",1]\n"},
		{"tasks", []string{"tasks"}, api.PathTasks,
			api.TasksResponse{Tasks: []api.Task{{Path: "a.md", Line: 4, Status: " ", Text: "water"}, {Path: "a.md", Line: 5, Status: "x", Done: true, Text: "buy"}}, Total: 2},
			"a.md:4: [ ] water\na.md:5: [x] buy\n"},
		{"tasks truncated", []string{"tasks", "--limit", "1"}, api.PathTasks,
			api.TasksResponse{Tasks: []api.Task{{Path: "a.md", Line: 4, Status: " ", Text: "water"}}, Total: 3, Truncated: true},
			"a.md:4: [ ] water\n(showing 1 of 3 tasks; raise --limit to see more)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			f.responses[tt.path] = tt.resp
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK || r.stdout != tt.want {
				t.Errorf("exit %d stdout %q (stderr %q), want %q", r.code, r.stdout, r.stderr, tt.want)
			}
		})
	}
}

func TestParityCommandJSONOutput(t *testing.T) {
	f := newFakeServer(t)
	f.responses[api.PathOrphans] = api.PathsResponse{Paths: []string{"a.md"}}
	r := runCLI(t, t.TempDir(), connEnv(f), "", "orphans", "--json")
	var got api.PathsResponse
	if r.code != exitOK || json.Unmarshal([]byte(r.stdout), &got) != nil || !reflect.DeepEqual(got.Paths, []string{"a.md"}) {
		t.Errorf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestParityCommandErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		code int
	}{
		{"outline needs a path", []string{"outline"}, exitUsage},
		{"outline takes one path", []string{"outline", "a", "b"}, exitUsage},
		{"aliases takes no arguments", []string{"aliases", "x"}, exitUsage},
		{"folders takes one prefix", []string{"folders", "a", "b"}, exitUsage},
		{"tasks rejects both filters", []string{"tasks", "--todo", "--done"}, exitUsage},
		{"unknown flag", []string{"orphans", "--bogus"}, exitUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			if r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...); r.code != tt.code {
				t.Errorf("exit %d (stderr %q), want %d", r.code, r.stderr, tt.code)
			}
		})
	}

	t.Run("not found maps to its exit code", func(t *testing.T) {
		f := newFakeServer(t)
		f.status = 404
		f.errBody = `{"error":{"code":"not_found","message":"no file matches"}}`
		r := runCLI(t, t.TempDir(), connEnv(f), "", "outline", "[[nope]]")
		if r.code != exitNotFound || !strings.Contains(r.stderr, "not_found") {
			t.Errorf("exit %d stderr %q", r.code, r.stderr)
		}
	})
}
