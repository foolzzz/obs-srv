package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestHistorySubcommandRequests(t *testing.T) {
	tests := []struct {
		name string
		args []string
		path string
		want map[string]any
	}{
		{"history default limit", []string{"history", "recipes/soup.md"}, api.PathHistory,
			map[string]any{"path": "recipes/soup.md"}},
		{"history with limit", []string{"history", "recipes/soup.md", "--limit", "5"}, api.PathHistory,
			map[string]any{"path": "recipes/soup.md", "limit": float64(5)}},
		{"history:read", []string{"history:read", "recipes/soup.md", "a1b2c3d4"}, api.PathHistoryRead,
			map[string]any{"path": "recipes/soup.md", "commit": "a1b2c3d4"}},
		{"history:diff against work tree", []string{"history:diff", "recipes/soup.md", "a1b2c3d4"}, api.PathHistoryDiff,
			map[string]any{"path": "recipes/soup.md", "from": "a1b2c3d4"}},
		{"history:diff between commits", []string{"history:diff", "recipes/soup.md", "a1b2c3d4", "e5f60718"}, api.PathHistoryDiff,
			map[string]any{"path": "recipes/soup.md", "from": "a1b2c3d4", "to": "e5f60718"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			if f.last.URL.Path != tt.path {
				t.Fatalf("path = %s, want %s", f.last.URL.Path, tt.path)
			}
			got := f.body(t)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("body = %#v\nwant   %#v", got, tt.want)
			}
		})
	}
}

func TestHistoryHumanAndJSONOutput(t *testing.T) {
	f := newFakeServer(t)
	ts1 := time.Date(2026, 5, 10, 9, 30, 0, 0, time.UTC)
	ts2 := time.Date(2026, 5, 11, 14, 5, 0, 0, time.UTC)
	ts3 := time.Date(2026, 5, 12, 18, 45, 0, 0, time.UTC)
	fullCommit := "0123456789abcdef0123456789abcdef01234567"

	f.responses[api.PathHistory] = api.HistoryResponse{
		Path: "recipes/番茄汤.md",
		Entries: []api.HistoryEntry{
			{CommitInfo: api.CommitInfo{Hash: "aaaa1111bbbb2222cccc3333dddd4444eeee5555", Author: "carol", Time: ts3, Subject: "rename to Chinese"}, Change: "R", OldPath: "recipes/soup.md"},
			{CommitInfo: api.CommitInfo{Hash: "bbbb2222cccc3333dddd4444eeee5555ffff6666", Author: "bob", Time: ts2, Subject: "rename draft"}, Change: "R", OldPath: "recipes/draft.md"},
			{CommitInfo: api.CommitInfo{Hash: fullCommit, Author: "alice", Time: ts1, Subject: "initial recipe"}, Change: "A"},
		},
	}
	f.responses[api.PathHistoryRead] = api.HistoryReadResponse{
		Path:    "recipes/番茄汤.md",
		Commit:  fullCommit,
		Content: "# Soup\nRoast tomatoes.",
		SHA256:  "deadbeef01",
	}
	f.responses[api.PathHistoryDiff] = api.HistoryDiffResponse{
		Path: "recipes/番茄汤.md",
		From: fullCommit,
		Diff: "--- a/recipes/番茄汤.md\n+++ b/recipes/番茄汤.md\n@@ -1 +1,2 @@\n # Soup\n+Add basil.\n",
	}

	// Human output for history tracks chained renames.
	r := runCLI(t, t.TempDir(), connEnv(f), "", "history", "recipes/番茄汤.md")
	if r.code != exitOK {
		t.Fatalf("history exit %d: %s", r.code, r.stderr)
	}
	wantHistory := strings.Join([]string{
		"aaaa1111  2026-05-12 18:45  carol  R  rename to Chinese  (recipes/soup.md -> recipes/番茄汤.md)",
		"bbbb2222  2026-05-11 14:05  bob  R  rename draft  (recipes/draft.md -> recipes/soup.md)",
		"01234567  2026-05-10 09:30  alice  A  initial recipe",
	}, "\n") + "\n"
	if r.stdout != wantHistory {
		t.Errorf("history stdout =\n%s\nwant:\n%s", r.stdout, wantHistory)
	}

	// Human output for history:read prints header with full commit & sha256 + content.
	r = runCLI(t, t.TempDir(), connEnv(f), "", "history:read", "recipes/番茄汤.md", "01234567")
	if r.code != exitOK {
		t.Fatalf("history:read exit %d: %s", r.code, r.stderr)
	}
	wantRead := "== recipes/番茄汤.md  commit=" + fullCommit + "  sha256=deadbeef01 ==\n# Soup\nRoast tomatoes.\n"
	if r.stdout != wantRead {
		t.Errorf("history:read stdout =\n%q\nwant:\n%q", r.stdout, wantRead)
	}

	// Human output for history:diff prints unified diff.
	r = runCLI(t, t.TempDir(), connEnv(f), "", "history:diff", "recipes/番茄汤.md", "01234567")
	if r.code != exitOK {
		t.Fatalf("history:diff exit %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "+Add basil.\n") {
		t.Errorf("history:diff stdout = %q", r.stdout)
	}

	// JSON output for all three commands.
	r = runCLI(t, t.TempDir(), connEnv(f), "", "--json", "history", "recipes/番茄汤.md")
	if r.code != exitOK {
		t.Fatalf("history --json exit %d: %s", r.code, r.stderr)
	}
	var hr api.HistoryResponse
	if err := json.Unmarshal([]byte(r.stdout), &hr); err != nil || len(hr.Entries) != 3 {
		t.Fatalf("history --json bad: %v\n%s", err, r.stdout)
	}

	r = runCLI(t, t.TempDir(), connEnv(f), "", "--json", "history:read", "recipes/番茄汤.md", "01234567")
	if r.code != exitOK {
		t.Fatalf("history:read --json exit %d: %s", r.code, r.stderr)
	}
	var hrr api.HistoryReadResponse
	if err := json.Unmarshal([]byte(r.stdout), &hrr); err != nil || hrr.Commit != fullCommit {
		t.Fatalf("history:read --json bad: %v\n%s", err, r.stdout)
	}

	r = runCLI(t, t.TempDir(), connEnv(f), "", "--json", "history:diff", "recipes/番茄汤.md", "01234567")
	if r.code != exitOK {
		t.Fatalf("history:diff --json exit %d: %s", r.code, r.stderr)
	}
	var hdr api.HistoryDiffResponse
	if err := json.Unmarshal([]byte(r.stdout), &hdr); err != nil || !strings.Contains(hdr.Diff, "+Add basil.") {
		t.Fatalf("history:diff --json bad: %v\n%s", err, r.stdout)
	}
}

type recordedCall struct {
	path string
	body map[string]any
}

type restoreFake struct {
	*httptest.Server
	calls      []recordedCall
	fileExists bool
	histErr    *api.Error
	histResp   api.HistoryReadResponse
	applyErr   *api.Error
	applyResp  api.ApplyResponse
}

func newRestoreFake(t *testing.T, rf *restoreFake) *restoreFake {
	t.Helper()
	rf.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		rf.calls = append(rf.calls, recordedCall{path: r.URL.Path, body: body})

		switch r.URL.Path {
		case api.PathHistoryRead:
			if rf.histErr != nil {
				w.WriteHeader(rf.histErr.Code.HTTPStatus())
				_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: rf.histErr})
				return
			}
			_ = json.NewEncoder(w).Encode(rf.histResp)
		case api.PathRead:
			if !rf.fileExists {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: api.Errorf(api.CodeNotFound, "not found")})
				return
			}
			_ = json.NewEncoder(w).Encode(api.ReadResponse{
				Results: []api.ReadResult{{NoteMeta: api.NoteMeta{Path: rf.histResp.Path, SHA256: "currentsha"}}},
			})
		case api.PathApply:
			if rf.applyErr != nil {
				w.WriteHeader(rf.applyErr.Code.HTTPStatus())
				_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: rf.applyErr})
				return
			}
			_ = json.NewEncoder(w).Encode(rf.applyResp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(rf.Close)
	return rf
}

func TestRestoreExistingAndDeletedFiles(t *testing.T) {
	fullCommit := "0123456789abcdef0123456789abcdef01234567"

	t.Run("overwrite existing file with sha and allow-mine", func(t *testing.T) {
		rf := newRestoreFake(t, &restoreFake{
			fileExists: true,
			histResp:   api.HistoryReadResponse{Path: "mine/notes.md", Commit: fullCommit, Content: "old text\n", SHA256: "oldsha"},
			applyResp:  api.ApplyResponse{Commit: "newcommit", Results: []api.OpResult{{Op: api.OpWrite, Path: "mine/notes.md", SHA256: "oldsha"}}},
		})
		r := runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rf.URL, "OBS_TOKEN": "tok"}, "",
			"restore", "mine/notes.md", "01234567", "--sha", "currentsha", "-m", "revert note", "--allow-mine")
		if r.code != exitOK {
			t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
		}
		if len(rf.calls) != 2 || rf.calls[0].path != api.PathHistoryRead || rf.calls[1].path != api.PathApply {
			t.Fatalf("calls = %+v", rf.calls)
		}
		wantApply := map[string]any{
			"reason": "revert note",
			"flags":  map[string]any{"allow_mine": true},
			"ops": []any{map[string]any{
				"op":      "write",
				"path":    "mine/notes.md",
				"sha256":  "currentsha",
				"content": "old text\n",
			}},
		}
		if !reflect.DeepEqual(rf.calls[1].body, wantApply) {
			t.Errorf("apply body = %#v\nwant         %#v", rf.calls[1].body, wantApply)
		}
		if !strings.Contains(r.stdout, "committed newcommit\n") || !strings.Contains(r.stdout, "write mine/notes.md sha256=oldsha\n") {
			t.Errorf("stdout = %q", r.stdout)
		}
	})

	t.Run("restore deleted file without sha creates with empty sha256", func(t *testing.T) {
		rf := newRestoreFake(t, &restoreFake{
			fileExists: false,
			histResp:   api.HistoryReadResponse{Path: "codex-mem/gone.md", Commit: fullCommit, Content: "restored body\n", SHA256: "oldsha"},
			applyResp:  api.ApplyResponse{Commit: "restored123", Results: []api.OpResult{{Op: api.OpWrite, Path: "codex-mem/gone.md", SHA256: "oldsha"}}},
		})
		r := runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rf.URL, "OBS_TOKEN": "tok"}, "",
			"restore", "codex-mem/gone.md", "01234567", "-m", "restore deleted note")
		if r.code != exitOK {
			t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
		}
		if len(rf.calls) != 3 || rf.calls[0].path != api.PathHistoryRead || rf.calls[1].path != api.PathRead || rf.calls[2].path != api.PathApply {
			t.Fatalf("calls = %+v", rf.calls)
		}
		wantApply := map[string]any{
			"reason": "restore deleted note",
			"ops": []any{map[string]any{
				"op":      "write",
				"path":    "codex-mem/gone.md",
				"sha256":  "",
				"content": "restored body\n",
			}},
		}
		if !reflect.DeepEqual(rf.calls[2].body, wantApply) {
			t.Errorf("apply body = %#v\nwant         %#v", rf.calls[2].body, wantApply)
		}
		if !strings.Contains(r.stdout, "committed restored123\n") {
			t.Errorf("stdout = %q", r.stdout)
		}
	})

	t.Run("restore existing file without sha fails with usage error and does not apply", func(t *testing.T) {
		rf := newRestoreFake(t, &restoreFake{
			fileExists: true,
			histResp:   api.HistoryReadResponse{Path: "codex-mem/live.md", Commit: fullCommit, Content: "old\n", SHA256: "oldsha"},
		})
		r := runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rf.URL, "OBS_TOKEN": "tok"}, "",
			"restore", "codex-mem/live.md", "01234567", "-m", "revert")
		if r.code != exitUsage {
			t.Fatalf("exit %d, want %d; stderr: %s", r.code, exitUsage, r.stderr)
		}
		if len(rf.calls) != 2 || rf.calls[0].path != api.PathHistoryRead || rf.calls[1].path != api.PathRead {
			t.Fatalf("calls = %+v (must not call Apply)", rf.calls)
		}
	})

	t.Run("restore json output", func(t *testing.T) {
		rf := newRestoreFake(t, &restoreFake{
			fileExists: false,
			histResp:   api.HistoryReadResponse{Path: "codex-mem/gone.md", Commit: fullCommit, Content: "body\n", SHA256: "oldsha"},
			applyResp:  api.ApplyResponse{Commit: "c999", Results: []api.OpResult{{Op: api.OpWrite, Path: "codex-mem/gone.md", SHA256: "oldsha"}}},
		})
		r := runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rf.URL, "OBS_TOKEN": "tok"}, "",
			"--json", "restore", "codex-mem/gone.md", "01234567", "-m", "restore")
		if r.code != exitOK {
			t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
		}
		var got api.ApplyResponse
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.Commit != "c999" {
			t.Fatalf("json stdout = %q, err = %v", r.stdout, err)
		}
	})

	t.Run("restore propagates conflict and not_found exit codes", func(t *testing.T) {
		rfNotFound := newRestoreFake(t, &restoreFake{
			histErr: api.Errorf(api.CodeNotFound, "commit not found"),
		})
		r := runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rfNotFound.URL, "OBS_TOKEN": "tok"}, "",
			"restore", "codex-mem/a.md", "deadbeef", "--sha", "s", "-m", "revert")
		if r.code != exitNotFound {
			t.Fatalf("not_found exit = %d, want %d", r.code, exitNotFound)
		}

		rfConflict := newRestoreFake(t, &restoreFake{
			fileExists: true,
			histResp:   api.HistoryReadResponse{Path: "codex-mem/a.md", Commit: fullCommit, Content: "old\n"},
			applyErr:   api.Errorf(api.CodeConflict, "sha256 mismatch"),
		})
		r = runCLI(t, t.TempDir(), map[string]string{"OBS_URL": rfConflict.URL, "OBS_TOKEN": "tok"}, "",
			"restore", "codex-mem/a.md", "01234567", "--sha", "stale", "-m", "revert")
		if r.code != exitConflict {
			t.Fatalf("conflict exit = %d, want %d", r.code, exitConflict)
		}
	})
}

func TestHistoryUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"history no path", []string{"history"}},
		{"history too many args", []string{"history", "a.md", "b.md"}},
		{"history:read missing commit", []string{"history:read", "a.md"}},
		{"history:read too many args", []string{"history:read", "a.md", "abcd", "extra"}},
		{"history:diff missing from", []string{"history:diff", "a.md"}},
		{"history:diff too many args", []string{"history:diff", "a.md", "abcd", "ef01", "extra"}},
		{"restore missing commit", []string{"restore", "a.md", "-m", "r"}},
		{"restore missing reason", []string{"restore", "a.md", "abcd", "--sha", "s"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitUsage {
				t.Fatalf("exit %d, want %d; stderr: %s", r.code, exitUsage, r.stderr)
			}
			if f.last != nil {
				t.Errorf("usage error must not reach server (got %s)", f.last.URL.Path)
			}
		})
	}
}
