package service

import (
	"context"
	"reflect"
	"testing"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestGraphMethodsRequireCallerAndSnapshot(t *testing.T) {
	calls := map[string]func(s *Service, ctx context.Context) error{
		"Outline": func(s *Service, ctx context.Context) error {
			_, err := s.Outline(ctx, api.OutlineRequest{Path: "a.md"})
			return err
		},
		"Aliases": func(s *Service, ctx context.Context) error {
			_, err := s.Aliases(ctx, api.AliasesRequest{})
			return err
		},
		"Orphans":  func(s *Service, ctx context.Context) error { _, err := s.Orphans(ctx, api.GraphRequest{}); return err },
		"Deadends": func(s *Service, ctx context.Context) error { _, err := s.Deadends(ctx, api.GraphRequest{}); return err },
		"Folders": func(s *Service, ctx context.Context) error {
			_, err := s.Folders(ctx, api.FoldersRequest{})
			return err
		},
		"Properties": func(s *Service, ctx context.Context) error {
			_, err := s.Properties(ctx, api.PropertiesRequest{})
			return err
		},
		"Tasks": func(s *Service, ctx context.Context) error { _, err := s.Tasks(ctx, api.TasksRequest{}); return err },
	}
	for name, call := range calls {
		t.Run(name+" without caller", func(t *testing.T) {
			wantCode(t, call(newFixture(t, nil).svc, context.Background()), api.CodeUnauthorized)
		})
		t.Run(name+" without snapshot", func(t *testing.T) {
			f := newFixture(t, nil)
			f.ix.snap = nil
			wantCode(t, call(f.svc, asCaller("alice")), api.CodeNotReady)
		})
	}
}

func TestOutline(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	tests := []struct {
		name string
		req  api.OutlineRequest
		path string
		code api.ErrorCode
	}{
		{"exact path", api.OutlineRequest{Path: "codex-mem/topic/watering.md"}, "codex-mem/topic/watering.md", ""},
		{"link text", api.OutlineRequest{Path: "[[watering]]"}, "codex-mem/topic/watering.md", ""},
		{"relative link uses from", api.OutlineRequest{Path: "[[#Watering schedule]]", From: "codex-mem/topic/watering.md"}, "codex-mem/topic/watering.md", ""},
		{"empty path", api.OutlineRequest{}, "", api.CodeBadRequest},
		{"not found", api.OutlineRequest{Path: "[[no such note]]"}, "", api.CodeNotFound},
		{"attachment is not markdown", api.OutlineRequest{Path: "img/leaf.png"}, "", api.CodeBadRequest},
		{"traversal", api.OutlineRequest{Path: "../x.md"}, "", api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.Outline(ctx, tc.req)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || resp.Path != tc.path || len(resp.Headings) == 0 || resp.Headings[0].Line < 1 {
				t.Fatalf("got %+v, %v", resp, err)
			}
		})
	}
}

func TestGraphSpaceFilters(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")

	t.Run("empty spaces means every space", func(t *testing.T) {
		resp, err := s.Orphans(ctx, api.GraphRequest{})
		if err != nil || !contains(resp.Paths, "generated/stray/orphan.md") {
			t.Fatalf("got %+v, %v", resp, err)
		}
	})
	t.Run("space restricts results", func(t *testing.T) {
		resp, err := s.Orphans(ctx, api.GraphRequest{Spaces: []string{"mine"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range resp.Paths {
			if len(p) < 5 || p[:5] != "mine/" {
				t.Errorf("path %q outside space", p)
			}
		}
	})
	t.Run("unknown space", func(t *testing.T) {
		_, err := s.Deadends(ctx, api.GraphRequest{Spaces: []string{"nope"}})
		wantCode(t, err, api.CodeBadRequest)
		_, err = s.Aliases(ctx, api.AliasesRequest{Spaces: []string{"nope"}})
		wantCode(t, err, api.CodeBadRequest)
		_, err = s.Properties(ctx, api.PropertiesRequest{Spaces: []string{"nope"}})
		wantCode(t, err, api.CodeBadRequest)
		_, err = s.Folders(ctx, api.FoldersRequest{Spaces: []string{"nope"}})
		wantCode(t, err, api.CodeBadRequest)
		_, err = s.Tasks(ctx, api.TasksRequest{Spaces: []string{"nope"}})
		wantCode(t, err, api.CodeBadRequest)
	})
	t.Run("deadends with all lists attachments", func(t *testing.T) {
		resp, err := s.Deadends(ctx, api.GraphRequest{All: true})
		if err != nil || !contains(resp.Paths, "img/leaf.png") {
			t.Fatalf("got %+v, %v", resp, err)
		}
	})
}

func TestFoldersUseSpacePrefixes(t *testing.T) {
	s := sampleService(t, 0)
	resp, err := s.Folders(asCaller("alice"), api.FoldersRequest{Spaces: []string{"mine"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range resp.Folders {
		got = append(got, f.Path)
	}
	want := []string{"mine", "mine/recipes", "mine/trips"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("folders = %v, want %v", got, want)
	}
	resp, err = s.Folders(asCaller("alice"), api.FoldersRequest{Prefix: "codex-mem/travel"})
	if err != nil || len(resp.Folders) != 1 || resp.Folders[0].Notes < 3 {
		t.Errorf("got %+v, %v", resp, err)
	}
}

func TestTasksValidationAndLimits(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	tests := []struct {
		name      string
		req       api.TasksRequest
		code      api.ErrorCode
		wantTasks int
		total     int
		truncated bool
	}{
		{"all", api.TasksRequest{PathGlob: "mine/chores.md"}, "", 6, 6, false},
		{"todo", api.TasksRequest{PathGlob: "mine/chores.md", Status: "todo"}, "", 3, 3, false},
		{"done", api.TasksRequest{PathGlob: "mine/chores.md", Status: "done"}, "", 3, 3, false},
		{"limit truncates", api.TasksRequest{PathGlob: "mine/chores.md", Limit: 2}, "", 2, 6, true},
		{"limit above max is clamped", api.TasksRequest{PathGlob: "mine/chores.md", Limit: 100000}, "", 6, 6, false},
		{"unknown status", api.TasksRequest{Status: "open"}, api.CodeBadRequest, 0, 0, false},
		{"negative limit", api.TasksRequest{Limit: -1}, api.CodeBadRequest, 0, 0, false},
		{"invalid glob", api.TasksRequest{PathGlob: "[a"}, api.CodeBadRequest, 0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.Tasks(ctx, tc.req)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || len(resp.Tasks) != tc.wantTasks || resp.Total != tc.total || resp.Truncated != tc.truncated {
				t.Fatalf("got %d tasks total=%d truncated=%v err=%v", len(resp.Tasks), resp.Total, resp.Truncated, err)
			}
		})
	}
}

func TestPropertiesAndAliases(t *testing.T) {
	s := sampleService(t, 0)
	ctx := asCaller("alice")
	props, err := s.Properties(ctx, api.PropertiesRequest{Name: "kind"})
	if err != nil || len(props.Properties) == 0 || len(props.Values) == 0 {
		t.Fatalf("got %+v, %v", props, err)
	}
	for i := 1; i < len(props.Values); i++ {
		if props.Values[i-1].Path > props.Values[i].Path {
			t.Fatalf("values not sorted: %+v", props.Values)
		}
	}
	al, err := s.Aliases(ctx, api.AliasesRequest{Spaces: []string{"codex-mem"}})
	if err != nil || len(al.Aliases) == 0 {
		t.Fatalf("got %+v, %v", al, err)
	}
}

func TestLintReportsSuspiciousTags(t *testing.T) {
	s := sampleService(t, 0)
	resp, err := s.Lint(asCaller("alice"), api.LintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, st := range resp.SuspiciousTags {
		if st.Reason == "contains CJK punctuation" {
			found = true
		}
	}
	if !found {
		t.Errorf("suspicious tags = %+v", resp.SuspiciousTags)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
