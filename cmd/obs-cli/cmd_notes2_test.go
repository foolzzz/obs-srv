package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func withLocalDay(t *testing.T, day time.Time) {
	t.Helper()
	old := localNow
	localNow = func() time.Time { return day }
	t.Cleanup(func() { localNow = old })
}

func TestPrependAndDailyRequests(t *testing.T) {
	withLocalDay(t, time.Date(2026, 12, 1, 23, 59, 0, 0, time.Local))
	textFile := filepath.Join(t.TempDir(), "t.txt")
	os.WriteFile(textFile, []byte("from file\n"), 0o600)
	missing := api.DailyResponse{Date: "2026-12-01", Path: "Journal/2026-12-01.md", Template: "# 2026-12-01\n"}
	existing := api.DailyResponse{Date: "2026-12-01", Path: "Journal/2026-12-01.md", Exists: true, Template: "# T\n"}
	tests := []struct {
		name      string
		args      []string
		stdin     string
		daily     *api.DailyResponse
		wantDaily map[string]any // expected request to /v1/daily, nil = not called
		wantApply map[string]any
	}{
		{name: "prepend text under heading", args: []string{"prepend", "a.md", "--heading", "Todo", "--text", "x", "-m", "r"},
			wantApply: map[string]any{"reason": "r", "ops": []any{map[string]any{"op": "prepend", "path": "a.md", "heading": "Todo", "text": "x"}}}},
		{name: "prepend from stdin with allow-mine", args: []string{"prepend", "a.md", "-m", "r", "--allow-mine"}, stdin: "top\n",
			wantApply: map[string]any{"reason": "r", "flags": map[string]any{"allow_mine": true}, "ops": []any{map[string]any{"op": "prepend", "path": "a.md", "text": "top\n"}}}},
		{name: "prepend from file", args: []string{"prepend", "a.md", "--file", textFile, "-m", "r"},
			wantApply: map[string]any{"reason": "r", "ops": []any{map[string]any{"op": "prepend", "path": "a.md", "text": "from file\n"}}}},
		{name: "daily append to existing note uses local date", args: []string{"daily:append", "--text", "- item", "-m", "log"}, daily: &existing,
			wantDaily: map[string]any{"date": "2026-12-01"},
			wantApply: map[string]any{"reason": "log", "ops": []any{map[string]any{"op": "append", "path": "Journal/2026-12-01.md", "text": "- item"}}}},
		{name: "daily append creates the note from its template in one batch", args: []string{"daily:append", "--date", "2026-12-01", "--heading", "Log", "-m", "log"}, stdin: "entry\n", daily: &missing,
			wantDaily: map[string]any{"date": "2026-12-01"},
			wantApply: map[string]any{"reason": "log", "ops": []any{
				map[string]any{"op": "write", "path": "Journal/2026-12-01.md", "sha256": "", "content": "# 2026-12-01\n"},
				map[string]any{"op": "append", "path": "Journal/2026-12-01.md", "heading": "Log", "text": "entry\n"},
			}}},
		{name: "daily prepend creates the note without template", args: []string{"daily:prepend", "--text", "hi", "-m", "log"},
			daily:     &api.DailyResponse{Date: "2026-12-01", Path: "2026-12-01.md"},
			wantDaily: map[string]any{"date": "2026-12-01"},
			wantApply: map[string]any{"reason": "log", "ops": []any{
				map[string]any{"op": "write", "path": "2026-12-01.md", "sha256": ""},
				map[string]any{"op": "prepend", "path": "2026-12-01.md", "text": "hi"},
			}}},
		{name: "daily prepend explicit date existing note", args: []string{"daily:prepend", "--date", "2025-02-03", "--text", "hi", "-m", "log"},
			daily:     &api.DailyResponse{Date: "2025-02-03", Path: "2025-02-03.md", Exists: true},
			wantDaily: map[string]any{"date": "2025-02-03"},
			wantApply: map[string]any{"reason": "log", "ops": []any{map[string]any{"op": "prepend", "path": "2025-02-03.md", "text": "hi"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			f.responses[api.PathApply] = api.ApplyResponse{Commit: "abc"}
			if tt.daily != nil {
				f.responses[api.PathDaily] = *tt.daily
			}
			var dailyBody map[string]any
			var seen []string
			f.Server.Config.Handler = recordPaths(f.Server.Config.Handler, &seen, f, &dailyBody)
			r := runCLI(t, t.TempDir(), connEnv(f), tt.stdin, tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			if !reflect.DeepEqual(dailyBody, tt.wantDaily) {
				t.Errorf("daily request = %#v, want %#v", dailyBody, tt.wantDaily)
			}
			if got := f.body(t); !reflect.DeepEqual(got, tt.wantApply) {
				t.Errorf("apply body = %#v\nwant       %#v", got, tt.wantApply)
			}
			if n := countPath(seen, api.PathApply); n != 1 {
				t.Errorf("apply called %d times, want 1 (one commit)", n)
			}
		})
	}
}

func TestPrependAndDailyUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"prepend without reason", []string{"prepend", "a.md", "--text", "x"}},
		{"prepend text and file", []string{"prepend", "a.md", "--text", "x", "--file", "f", "-m", "r"}},
		{"prepend without path", []string{"prepend", "--text", "x", "-m", "r"}},
		{"daily append without reason", []string{"daily:append", "--text", "x"}},
		{"wordcount both flags", []string{"wordcount", "a.md", "--words", "--characters"}},
		{"create without template", []string{"create", "a.md", "-m", "r"}},
		{"create without reason", []string{"create", "a.md", "--template", "T"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitUsage {
				t.Fatalf("exit %d, want %d; stderr: %s", r.code, exitUsage, r.stderr)
			}
			if f.last != nil {
				t.Errorf("request was sent despite usage error: %s", f.last.URL.Path)
			}
		})
	}
}

func TestWordCountOutput(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"both numbers", []string{"wordcount", "a.md"}, "words: 4\ncharacters: 27\n"},
		{"words only", []string{"wordcount", "a.md", "--words"}, "4\n"},
		{"characters only", []string{"wordcount", "a.md", "--characters"}, "27\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			f.responses[api.PathWordCount] = api.WordCountResponse{Path: "a.md", Words: 4, Characters: 27}
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK || r.stdout != tt.want {
				t.Fatalf("exit %d stdout %q (stderr %q), want %q", r.code, r.stdout, r.stderr, tt.want)
			}
			if got := f.body(t); !reflect.DeepEqual(got, map[string]any{"path": "a.md"}) {
				t.Errorf("body = %#v", got)
			}
		})
	}
}

func TestTemplatesCommands(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathTemplates] = api.TemplatesResponse{Folder: "Tpl", Templates: []string{"Recipe", "sub/Trip"}}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "templates")
		if r.code != exitOK || r.stdout != "Recipe\nsub/Trip\n" {
			t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
		}
	})
	t.Run("read resolved", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathTemplateRead] = api.TemplateReadResponse{Name: "Recipe", Path: "Tpl/Recipe.md", Content: "created: 2026-12-01\n"}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "template:read", "Recipe", "--resolve", "--title", "Soup", "--date", "2026-12-01")
		want := map[string]any{"name": "Recipe", "resolve": true, "title": "Soup", "date": "2026-12-01"}
		if r.code != exitOK || r.stdout != "created: 2026-12-01\n" || !reflect.DeepEqual(f.body(t), want) {
			t.Fatalf("exit %d stdout %q body %#v", r.code, r.stdout, f.body(t))
		}
	})
	t.Run("read unknown template exits 4", func(t *testing.T) {
		f := newFakeServer(t)
		f.status, f.errBody = 404, `{"error":{"code":"not_found","message":"template \"x\" not found"}}`
		r := runCLI(t, t.TempDir(), connEnv(f), "", "template:read", "x")
		if r.code != exitNotFound {
			t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
		}
	})
}

func TestCreateFromTemplate(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantRead  map[string]any
		wantPath  string
		wantTitle string
	}{
		{"title defaults to file name", []string{"create", "recipes/Tomato Soup.md", "--template", "Recipe", "-m", "new"},
			map[string]any{"name": "Recipe", "resolve": true, "title": "Tomato Soup"}, "recipes/Tomato Soup.md", ""},
		{"explicit title and missing extension", []string{"create", "trip", "--template", "Trip", "--title", "Lisbon", "-m", "new"},
			map[string]any{"name": "Trip", "resolve": true, "title": "Lisbon"}, "trip.md", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeServer(t)
			f.responses[api.PathTemplateRead] = api.TemplateReadResponse{Content: "resolved\n"}
			f.responses[api.PathApply] = api.ApplyResponse{Commit: "abc"}
			var readBody map[string]any
			var seen []string
			f.Server.Config.Handler = recordPaths(f.Server.Config.Handler, &seen, f, &readBody, api.PathTemplateRead)
			r := runCLI(t, t.TempDir(), connEnv(f), "", tt.args...)
			if r.code != exitOK {
				t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
			}
			if !reflect.DeepEqual(readBody, tt.wantRead) {
				t.Errorf("template request = %#v, want %#v", readBody, tt.wantRead)
			}
			want := map[string]any{"reason": "new", "ops": []any{map[string]any{"op": "write", "path": tt.wantPath, "sha256": "", "content": "resolved\n"}}}
			if got := f.body(t); !reflect.DeepEqual(got, want) {
				t.Errorf("apply body = %#v\nwant       %#v", got, want)
			}
		})
	}
}

func TestDailyPathAndRead(t *testing.T) {
	withLocalDay(t, time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local))
	t.Run("path prints the path", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathDaily] = api.DailyResponse{Date: "2026-12-01", Path: "Journal/2026-12-01.md"}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "daily:path")
		if r.code != exitOK || r.stdout != "Journal/2026-12-01.md\n" || !reflect.DeepEqual(f.body(t), map[string]any{"date": "2026-12-01"}) {
			t.Fatalf("exit %d stdout %q body %#v", r.code, r.stdout, f.body(t))
		}
	})
	t.Run("path with explicit date", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathDaily] = api.DailyResponse{Date: "2020-01-02", Path: "2020-01-02.md"}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "daily:path", "--date", "2020-01-02")
		if r.code != exitOK || !reflect.DeepEqual(f.body(t), map[string]any{"date": "2020-01-02"}) {
			t.Fatalf("exit %d body %#v", r.code, f.body(t))
		}
	})
	t.Run("read prints the note", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathDaily] = api.DailyResponse{Date: "2026-12-01", Path: "d.md", Exists: true}
		f.responses[api.PathRead] = api.ReadResponse{Results: []api.ReadResult{{NoteMeta: api.NoteMeta{Path: "d.md"}, Content: "hello\n", StartLine: 1, EndLine: 1, TotalLines: 1}}}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "daily:read")
		if r.code != exitOK || !containsAll(r.stdout, "d.md", "hello") {
			t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
		}
	})
	t.Run("read missing note exits 4", func(t *testing.T) {
		f := newFakeServer(t)
		f.responses[api.PathDaily] = api.DailyResponse{Date: "2026-12-01", Path: "d.md"}
		r := runCLI(t, t.TempDir(), connEnv(f), "", "daily:read")
		if r.code != exitNotFound {
			t.Fatalf("exit %d, want %d; stderr %s", r.code, exitNotFound, r.stderr)
		}
	})
}

// recordPaths wraps h so the request bodies of selected routes are captured
// and the apply body stays available through f.body. It records every path in
// seen. By default it captures /v1/daily; extra paths override that.
func recordPaths(h http.Handler, seen *[]string, f *fakeServer, capture *map[string]any, only ...string) http.Handler {
	want := api.PathDaily
	if len(only) > 0 {
		want = only[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.URL.Path)
		if r.URL.Path == want {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var m map[string]any
			if json.Unmarshal(body, &m) == nil {
				*capture = m
			}
		}
		h.ServeHTTP(w, r)
	})
}

func countPath(seen []string, p string) int {
	n := 0
	for _, s := range seen {
		if s == p {
			n++
		}
	}
	return n
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
