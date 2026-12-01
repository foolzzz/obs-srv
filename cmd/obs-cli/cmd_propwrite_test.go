package main

import (
	"reflect"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestPropertyAndTaskRequests(t *testing.T) {
	op := func(m map[string]any) map[string]any {
		return map[string]any{"reason": "r", "ops": []any{m}}
	}
	tests := []struct {
		name string
		args []string
		want map[string]any
	}{
		{"set text", []string{"property:set", "a.md", "status", "growing", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "status", "value": "growing"})},
		{"set text that looks like a number stays text", []string{"property:set", "a.md", "zip", "01234", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "zip", "value": "01234"})},
		{"set number", []string{"property:set", "a.md", "count", "3", "--type", "number", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "count", "value": float64(3)})},
		{"set fractional number", []string{"property:set", "a.md", "ratio", "1.5", "--type=number", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "ratio", "value": 1.5})},
		{"set boolean", []string{"property:set", "a.md", "done", "true", "--type", "boolean", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "done", "value": true})},
		{"set boolean false", []string{"property:set", "a.md", "done", "false", "--type", "boolean", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "done", "value": false})},
		{"set list trims items", []string{"property:set", "a.md", "tags", "garden, 番茄 ,soup", "--type", "list", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "tags", "value": []any{"garden", "番茄", "soup"}})},
		{"set empty list", []string{"property:set", "a.md", "tags", "", "--type", "list", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_set", "path": "a.md", "sha256": "s", "name": "tags", "value": []any{}})},
		{"remove", []string{"property:remove", "a.md", "status", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "prop_rm", "path": "a.md", "sha256": "s", "name": "status"})},
		{"task done", []string{"task", "a.md", "--line", "7", "--done", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "task", "path": "a.md", "sha256": "s", "line": float64(7), "status": "x"})},
		{"task todo", []string{"task", "a.md", "--line", "7", "--todo", "--sha", "s", "-m", "r"},
			op(map[string]any{"op": "task", "path": "a.md", "sha256": "s", "line": float64(7), "status": " "})},
		{"task custom status with allow-mine", []string{"task", "a.md", "--line", "2", "--status", "/", "--sha", "s", "-m", "r", "--allow-mine"},
			map[string]any{"reason": "r", "flags": map[string]any{"allow_mine": true},
				"ops": []any{map[string]any{"op": "task", "path": "a.md", "sha256": "s", "line": float64(2), "status": "/"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			f.responses[api.PathApply] = api.ApplyResponse{Commit: "abc", Results: []api.OpResult{{Op: "x", Path: "a.md", SHA256: "n"}}}
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			if f.last.URL.Path != api.PathApply {
				t.Fatalf("path = %s", f.last.URL.Path)
			}
			if got := f.body(t); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("body = %#v\nwant   %#v", got, tt.want)
			}
		})
	}
}

func TestPropertyAndTaskUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"set without sha", []string{"property:set", "a.md", "k", "v", "-m", "r"}},
		{"set without reason", []string{"property:set", "a.md", "k", "v", "--sha", "s"}},
		{"set missing value", []string{"property:set", "a.md", "k", "--sha", "s", "-m", "r"}},
		{"set bad number", []string{"property:set", "a.md", "k", "abc", "--type", "number", "--sha", "s", "-m", "r"}},
		{"set bad boolean", []string{"property:set", "a.md", "k", "yes", "--type", "boolean", "--sha", "s", "-m", "r"}},
		{"set bad type", []string{"property:set", "a.md", "k", "v", "--type", "date", "--sha", "s", "-m", "r"}},
		{"remove without sha", []string{"property:remove", "a.md", "k", "-m", "r"}},
		{"remove missing name", []string{"property:remove", "a.md", "--sha", "s", "-m", "r"}},
		{"task without line", []string{"task", "a.md", "--done", "--sha", "s", "-m", "r"}},
		{"task without status flag", []string{"task", "a.md", "--line", "1", "--sha", "s", "-m", "r"}},
		{"task two status flags", []string{"task", "a.md", "--line", "1", "--done", "--todo", "--sha", "s", "-m", "r"}},
		{"task long status", []string{"task", "a.md", "--line", "1", "--status", "xx", "--sha", "s", "-m", "r"}},
		{"task empty status", []string{"task", "a.md", "--line", "1", "--status", "", "--sha", "s", "-m", "r"}},
		{"task without sha", []string{"task", "a.md", "--line", "1", "--done", "-m", "r"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitUsage {
				t.Fatalf("exit %d, want usage; stderr: %s", r.code, r.stderr)
			}
			if f.last != nil {
				t.Fatal("request sent despite usage error")
			}
		})
	}
}
