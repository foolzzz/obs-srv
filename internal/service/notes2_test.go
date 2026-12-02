package service

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// notes2Service serves a temporary vault holding files through a real index.
// "Now" is 2026-12-01 23:30 UTC, which is already 2026-12-02 in Asia/Shanghai.
func notes2Service(t *testing.T, files map[string]string, loc string) *Service {
	t.Helper()
	root := t.TempDir()
	for p, c := range files {
		abs := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	zs, err := space.NewSet(space.Default())
	if err != nil {
		t.Fatal(err)
	}
	ix := index.New(root, zs)
	if err := ix.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	l, err := time.LoadLocation(loc)
	if err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(d *Deps) {
		d.Index, d.Spaces, d.Root, d.Location = ix, zs, root, l
		d.Now = func() time.Time { return time.Date(2026, 12, 1, 23, 30, 15, 0, time.UTC) }
	}).svc
}

func TestWordCountService(t *testing.T) {
	s := notes2Service(t, map[string]string{
		"garden/tomato.md": "---\ntags: [a]\n---\nTomatoes need sun",
		"cook/rice.md":     "米饭 and rice",
		"cook/pic.png":     "x",
	}, "UTC")
	tests := []struct {
		name string
		req  api.WordCountRequest
		want api.WordCountResponse
		code api.ErrorCode
	}{
		{"by path", api.WordCountRequest{Path: "garden/tomato.md"}, api.WordCountResponse{Path: "garden/tomato.md", Words: 3, Characters: 17}, ""},
		{"by link text", api.WordCountRequest{Path: "[[rice]]"}, api.WordCountResponse{Path: "cook/rice.md", Words: 4, Characters: 11}, ""},
		{"not a note", api.WordCountRequest{Path: "cook/pic.png"}, api.WordCountResponse{}, api.CodeBadRequest},
		{"missing", api.WordCountRequest{Path: "nope.md"}, api.WordCountResponse{}, api.CodeNotFound},
		{"empty path", api.WordCountRequest{}, api.WordCountResponse{}, api.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.WordCount(asCaller("a"), tt.req)
			if tt.code != "" {
				wantCode(t, err, tt.code)
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestTemplatesList(t *testing.T) {
	notes := map[string]string{
		"Tpl/Recipe.md":        "r",
		"Tpl/sub/Trip plan.md": "t",
		"Tpl/readme.txt":       "x",
		"other/Note.md":        "n",
	}
	tests := []struct {
		name     string
		settings string
		want     api.TemplatesResponse
	}{
		{"no settings file", "", api.TemplatesResponse{Folder: "", Templates: []string{}}},
		{"empty folder", `{"folder":""}`, api.TemplatesResponse{Folder: "", Templates: []string{}}},
		{"invalid json falls back to defaults", `{`, api.TemplatesResponse{Folder: "", Templates: []string{}}},
		{"lists recursively and sorted", `{"folder":"Tpl"}`, api.TemplatesResponse{Folder: "Tpl", Templates: []string{"Recipe", "sub/Trip plan"}}},
		{"folder with slashes is normalised", `{"folder":"/Tpl/"}`, api.TemplatesResponse{Folder: "Tpl", Templates: []string{"Recipe", "sub/Trip plan"}}},
		{"folder without notes", `{"folder":"Nothing"}`, api.TemplatesResponse{Folder: "Nothing", Templates: []string{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{}
			for k, v := range notes {
				files[k] = v
			}
			if tt.settings != "" {
				files[".obsidian/templates.json"] = tt.settings
			}
			got, err := notes2Service(t, files, "UTC").Templates(asCaller("a"), api.TemplatesRequest{})
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestTemplateRead(t *testing.T) {
	body := "title: {{title}}\ncreated: {{date:YYYY-MM-DD}}\nd: {{date}}\nt: {{time}}\nt2: {{time:hh:mm A}}\nx: {{unknown}} {{title:x}}\n"
	files := map[string]string{
		".obsidian/templates.json": `{"folder":"Tpl","dateFormat":"DD/MM/YYYY","timeFormat":"H.mm"}`,
		"Tpl/Daily.md":             body,
	}
	s := notes2Service(t, files, "Asia/Shanghai")
	ctx := asCaller("a")
	tests := []struct {
		name string
		req  api.TemplateReadRequest
		want string
		code api.ErrorCode
	}{
		{"raw content", api.TemplateReadRequest{Name: "Daily"}, body, ""},
		{"extension tolerated", api.TemplateReadRequest{Name: "Daily.md"}, body, ""},
		{"case-insensitive name", api.TemplateReadRequest{Name: "daily"}, body, ""},
		{"resolve now in configured zone", api.TemplateReadRequest{Name: "Daily", Resolve: true, Title: "My Note"},
			"title: My Note\ncreated: 2026-12-02\nd: 02/12/2026\nt: 7.30\nt2: 07:30 AM\nx: {{unknown}} {{title:x}}\n", ""},
		{"resolve with day only keeps current clock", api.TemplateReadRequest{Name: "Daily", Resolve: true, Date: "2020-02-29"},
			"title: \ncreated: 2020-02-29\nd: 29/02/2020\nt: 7.30\nt2: 07:30 AM\nx: {{unknown}} {{title:x}}\n", ""},
		{"resolve with RFC 3339", api.TemplateReadRequest{Name: "Daily", Resolve: true, Date: "2021-03-04T05:06:07Z"},
			"title: \ncreated: 2021-03-04\nd: 04/03/2021\nt: 5.06\nt2: 05:06 AM\nx: {{unknown}} {{title:x}}\n", ""},
		{"bad date", api.TemplateReadRequest{Name: "Daily", Resolve: true, Date: "yesterday"}, "", api.CodeBadRequest},
		{"unknown template", api.TemplateReadRequest{Name: "Nope"}, "", api.CodeNotFound},
		{"empty name", api.TemplateReadRequest{}, "", api.CodeBadRequest},
		{"traversal", api.TemplateReadRequest{Name: "../x"}, "", api.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.TemplateRead(ctx, tt.req)
			if tt.code != "" {
				wantCode(t, err, tt.code)
				return
			}
			if err != nil || got.Content != tt.want || got.Path != "Tpl/Daily.md" {
				t.Fatalf("got %+v, %v; want content %q", got, err, tt.want)
			}
		})
	}

	t.Run("no templates folder configured", func(t *testing.T) {
		_, err := notes2Service(t, map[string]string{"a.md": "x"}, "UTC").TemplateRead(ctx, api.TemplateReadRequest{Name: "a"})
		wantCode(t, err, api.CodeNotFound)
	})
	t.Run("default formats", func(t *testing.T) {
		s := notes2Service(t, map[string]string{
			".obsidian/templates.json": `{"folder":"Tpl"}`,
			"Tpl/T.md":                 "{{date}} {{time}}",
		}, "UTC")
		got, err := s.TemplateRead(ctx, api.TemplateReadRequest{Name: "T", Resolve: true})
		if err != nil || got.Content != "2026-12-01 23:30" {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
}

func TestDaily(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		loc   string
		req   api.DailyRequest
		want  api.DailyResponse
	}{
		{
			name:  "defaults: root folder, no template, today in process zone",
			files: map[string]string{"a.md": "x"},
			loc:   "UTC",
			want:  api.DailyResponse{Date: "2026-12-01", Path: "2026-12-01.md"},
		},
		{
			name:  "today follows the configured zone",
			files: map[string]string{"a.md": "x"},
			loc:   "Asia/Shanghai",
			want:  api.DailyResponse{Date: "2026-12-02", Path: "2026-12-02.md"},
		},
		{
			name:  "explicit date and existing note",
			files: map[string]string{"2025-01-31.md": "x"},
			loc:   "UTC",
			req:   api.DailyRequest{Date: "2025-01-31"},
			want:  api.DailyResponse{Date: "2025-01-31", Path: "2025-01-31.md", Exists: true},
		},
		{
			name:  "folder and format with subfolders",
			files: map[string]string{".obsidian/daily-notes.json": `{"folder":"Journal/","format":"YYYY/MM/DD-ddd"}`},
			loc:   "UTC",
			req:   api.DailyRequest{Date: "2026-12-01"},
			want:  api.DailyResponse{Date: "2026-12-01", Path: "Journal/2026/12/01-Tue.md"},
		},
		{
			name: "template resolved with note title and day",
			files: map[string]string{
				".obsidian/daily-notes.json": `{"folder":"Daily","template":"Tpl/Day"}`,
				".obsidian/templates.json":   `{"folder":"Tpl","dateFormat":"YYYY.MM.DD"}`,
				"Tpl/Day.md":                 "# {{title}}\n{{date}} {{date:dddd}}\n",
			},
			loc:  "UTC",
			req:  api.DailyRequest{Date: "2026-03-04"},
			want: api.DailyResponse{Date: "2026-03-04", Path: "Daily/2026-03-04.md", Template: "# 2026-03-04\n2026.03.04 Wednesday\n"},
		},
		{
			name: "template with .md extension",
			files: map[string]string{
				".obsidian/daily-notes.json": `{"template":"Tpl/Day.md"}`,
				"Tpl/Day.md":                 "{{title}}",
			},
			loc:  "UTC",
			want: api.DailyResponse{Date: "2026-12-01", Path: "2026-12-01.md", Template: "2026-12-01"},
		},
		{
			name:  "configured template that does not exist yields no template",
			files: map[string]string{".obsidian/daily-notes.json": `{"template":"Tpl/Missing"}`},
			loc:   "UTC",
			want:  api.DailyResponse{Date: "2026-12-01", Path: "2026-12-01.md"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := notes2Service(t, tt.files, tt.loc).Daily(asCaller("a"), tt.req)
			if err != nil || got != tt.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}

	t.Run("bad date", func(t *testing.T) {
		_, err := notes2Service(t, map[string]string{"a.md": "x"}, "UTC").Daily(asCaller("a"), api.DailyRequest{Date: "12/01/2026"})
		wantCode(t, err, api.CodeBadRequest)
	})
}

func TestApplyAcceptsPrepend(t *testing.T) {
	f := newFixture(t, nil)
	_, err := f.svc.Apply(asCaller("a"), api.ApplyRequest{
		Reason: "r",
		Ops:    []api.Op{{Op: api.OpPrepend, Path: "notes/a.md", Text: "x"}},
	})
	if err != nil || f.store.calls != 1 || f.store.req.Ops[0].Op != api.OpPrepend {
		t.Fatalf("err = %v, store calls = %d", err, f.store.calls)
	}
}
