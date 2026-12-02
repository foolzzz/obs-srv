package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/auth"
	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/metrics"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type fakeIndex struct {
	snap    *index.Snapshot
	scans   int
	scanErr error
	onScan  func()
	// refreshed records the paths of each post-write Refresh.
	refreshed [][]string
}

func (f *fakeIndex) Current() *index.Snapshot { return f.snap }
func (f *fakeIndex) Scan(context.Context) ([]string, error) {
	f.scans++
	if f.onScan != nil {
		f.onScan()
	}
	return nil, f.scanErr
}

func (f *fakeIndex) Refresh(ctx context.Context, paths []string) ([]string, error) {
	f.refreshed = append(f.refreshed, paths)
	return f.Scan(ctx)
}

type fakeStore struct {
	calls  int
	caller string
	req    api.ApplyRequest
	err    error
	events *[]string
}

func (f *fakeStore) Apply(_ context.Context, caller string, req api.ApplyRequest) (api.ApplyResponse, error) {
	f.calls++
	f.caller, f.req = caller, req
	if f.events != nil {
		*f.events = append(*f.events, "store")
	}
	if f.err != nil {
		return api.ApplyResponse{}, f.err
	}
	return api.ApplyResponse{Commit: "abc123"}, nil
}

type fakeGit struct{ head string }

func (f fakeGit) Head(context.Context) (string, error) { return f.head, nil }
func (f fakeGit) Log(context.Context, time.Time, string) ([]gitx.LogEntry, error) {
	return nil, nil
}

func testSpaces(t *testing.T) *space.Set {
	t.Helper()
	zs := space.Default()
	for i := range zs {
		if zs[i].Name == "generated" {
			zs[i].Registered = []string{"generated/report/"}
		}
	}
	zs = append(zs, space.Space{Name: "archive", Prefix: "archive/", Git: true, Write: space.WriteDeny, SearchDefault: true})
	set, err := space.NewSet(zs)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

type fixture struct {
	svc   *Service
	ix    *fakeIndex
	store *fakeStore
	m     *metrics.Metrics
}

func newFixture(t *testing.T, mutate func(*Deps)) *fixture {
	t.Helper()
	f := &fixture{
		ix:    &fakeIndex{snap: &index.Snapshot{}},
		store: &fakeStore{},
		m:     metrics.New(),
	}
	d := Deps{
		Index: f.ix, Store: f.store, Spaces: testSpaces(t), Metrics: f.m,
		Version: "v-test", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&d)
	}
	f.svc = New(d)
	return f
}

func asCaller(name string) context.Context {
	return auth.WithCaller(context.Background(), auth.Caller{Name: name})
}

func wantCode(t *testing.T, err error, code api.ErrorCode) {
	t.Helper()
	if !api.IsCode(err, code) {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestEveryMethodRequiresACaller(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	calls := map[string]func() error{
		"Status":    func() error { _, err := f.svc.Status(ctx); return err },
		"Search":    func() error { _, err := f.svc.Search(ctx, api.SearchRequest{Query: "x"}); return err },
		"Grep":      func() error { _, err := f.svc.Grep(ctx, api.GrepRequest{Pattern: "x"}); return err },
		"Ls":        func() error { _, err := f.svc.Ls(ctx, api.LsRequest{}); return err },
		"Read":      func() error { _, err := f.svc.Read(ctx, api.ReadRequest{Paths: []string{"a.md"}}); return err },
		"Backlinks": func() error { _, err := f.svc.Backlinks(ctx, api.LinksRequest{Path: "a.md"}); return err },
		"Outlinks":  func() error { _, err := f.svc.Outlinks(ctx, api.LinksRequest{Path: "a.md"}); return err },
		"Resolve":   func() error { _, err := f.svc.Resolve(ctx, api.ResolveRequest{Link: "a"}); return err },
		"Tags":      func() error { _, err := f.svc.Tags(ctx, api.TagsRequest{}); return err },
		"Lint":      func() error { _, err := f.svc.Lint(ctx, api.LintRequest{}); return err },
		"Apply": func() error {
			_, err := f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "a.md", Text: "x"}}})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			wantCode(t, call(), api.CodeUnauthorized)
		})
	}
	if f.store.calls != 0 {
		t.Error("store reached without a caller")
	}
}

func TestEveryMethodReportsNotReadyBeforeTheFirstSnapshot(t *testing.T) {
	f := newFixture(t, nil)
	f.ix.snap = nil
	ctx := asCaller("alice")
	_, err := f.svc.Status(ctx)
	wantCode(t, err, api.CodeNotReady)
	_, err = f.svc.Search(ctx, api.SearchRequest{Query: "x"})
	wantCode(t, err, api.CodeNotReady)
	_, err = f.svc.Read(ctx, api.ReadRequest{Paths: []string{"a.md"}})
	wantCode(t, err, api.CodeNotReady)
	_, err = f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "a.md"}}})
	wantCode(t, err, api.CodeNotReady)
}

func TestStatusReportsCountsModeAndCaller(t *testing.T) {
	built := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f := newFixture(t, func(d *Deps) {
		d.ReadOnly = true
		d.Git = fakeGit{head: "deadbeef"}
	})
	f.ix.snap = &index.Snapshot{
		Files:   map[string]*index.File{"a.md": {}, "b.png": {}},
		Notes:   map[string]*index.Note{"a.md": {}},
		BuiltAt: built,
	}
	got, err := f.svc.Status(asCaller("alice"))
	if err != nil {
		t.Fatal(err)
	}
	want := api.StatusResponse{Version: "v-test", Notes: 1, Files: 2, ReadOnly: true, LastScan: built, HeadCommit: "deadbeef", Caller: "alice"}
	if got != want {
		t.Errorf("status = %+v, want %+v", got, want)
	}
}

func TestNormalizeSearch(t *testing.T) {
	tests := []struct {
		name  string
		in    api.SearchRequest
		limit int
		code  api.ErrorCode
	}{
		{"default limit", api.SearchRequest{Query: "tomato"}, 10, ""},
		{"zero limit", api.SearchRequest{Query: "tomato", Limit: 0}, 10, ""},
		{"negative limit", api.SearchRequest{Query: "tomato", Limit: -4}, 10, ""},
		{"in range", api.SearchRequest{Query: "tomato", Limit: 7}, 7, ""},
		{"clamped to max", api.SearchRequest{Query: "tomato", Limit: 500}, 200, ""},
		{"obsidian mode accepted", api.SearchRequest{Mode: api.SearchObsidian, Query: "tag:x"}, 10, ""},
		{"unknown mode", api.SearchRequest{Mode: "fuzzy", Query: "x"}, 0, api.CodeBadRequest},
		{"empty query", api.SearchRequest{Query: ""}, 0, api.CodeBadRequest},
		{"blank query", api.SearchRequest{Query: "  \t"}, 0, api.CodeBadRequest},
		{"500 characters", api.SearchRequest{Query: strings.Repeat("字", 500)}, 10, ""},
		{"501 characters", api.SearchRequest{Query: strings.Repeat("字", 501)}, 0, api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeSearch(tc.in)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || got.Limit != tc.limit {
				t.Fatalf("limit = %d err = %v, want %d", got.Limit, err, tc.limit)
			}
		})
	}
}

func TestNormalizeGrep(t *testing.T) {
	tests := []struct {
		name        string
		in          api.GrepRequest
		limit, ctxn int
		code        api.ErrorCode
	}{
		{"defaults", api.GrepRequest{Pattern: "tom.to"}, 200, 0, ""},
		{"limit clamped", api.GrepRequest{Pattern: "x", Limit: 99999}, 2000, 0, ""},
		{"context clamped high", api.GrepRequest{Pattern: "x", Context: 50}, 200, 10, ""},
		{"context clamped low", api.GrepRequest{Pattern: "x", Context: -3}, 200, 0, ""},
		{"empty pattern", api.GrepRequest{}, 0, 0, api.CodeBadRequest},
		{"long pattern", api.GrepRequest{Pattern: strings.Repeat("a", 1001)}, 0, 0, api.CodeBadRequest},
		{"max pattern", api.GrepRequest{Pattern: strings.Repeat("a", 1000)}, 200, 0, ""},
		{"invalid regexp", api.GrepRequest{Pattern: "(unclosed"}, 0, 0, api.CodeBadRequest},
		{"lookahead is not RE2", api.GrepRequest{Pattern: "a(?=b)"}, 0, 0, api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeGrep(tc.in)
			if tc.code != "" {
				wantCode(t, err, tc.code)
				return
			}
			if err != nil || got.Limit != tc.limit || got.Context != tc.ctxn {
				t.Fatalf("limit=%d context=%d err=%v, want %d %d", got.Limit, got.Context, err, tc.limit, tc.ctxn)
			}
		})
	}
}

func TestParseLines(t *testing.T) {
	tests := []struct {
		in   string
		want lineRange
		bad  bool
	}{
		{"3-7", lineRange{3, 7}, false},
		{"5-5", lineRange{5, 5}, false},
		{"4-", lineRange{4, 0}, false},
		{"-9", lineRange{0, 9}, false},
		{" 2-3 ", lineRange{2, 3}, false},
		{"", lineRange{}, true},
		{"-", lineRange{}, true},
		{"7", lineRange{}, true},
		{"0-3", lineRange{}, true},
		{"-0", lineRange{}, true},
		{"7-3", lineRange{}, true},
		{"a-b", lineRange{}, true},
		{"1-2-3", lineRange{}, true},
		{"-2-3", lineRange{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseLines(tc.in)
			if tc.bad {
				wantCode(t, err, api.CodeBadRequest)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestSectionRange(t *testing.T) {
	hs := []ofm.Heading{
		{Level: 1, Text: "Garden", Line: 1},
		{Level: 2, Text: "Tomatoes", Line: 3},
		{Level: 3, Text: "Pruning", Line: 5},
		{Level: 2, Text: "Herbs", Line: 9},
		{Level: 1, Text: "Kitchen", Line: 12},
	}
	tests := []struct {
		name     string
		heading  string
		from, to int
		ok       bool
	}{
		{"stops at next sibling", "Tomatoes", 3, 8, true},
		{"includes deeper headings", "Garden", 1, 11, true},
		{"deepest", "Pruning", 5, 8, true},
		{"runs to end of file", "Kitchen", 12, 20, true},
		{"last sibling before higher heading", "Herbs", 9, 11, true},
		{"case insensitive", "tomatoes", 3, 8, true},
		{"missing", "Soil", 0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			from, to, ok := sectionRange(hs, tc.heading, 20)
			if ok != tc.ok || from != tc.from || to != tc.to {
				t.Fatalf("got %d-%d %v, want %d-%d %v", from, to, ok, tc.from, tc.to, tc.ok)
			}
		})
	}
}

func TestTakeLinesTruncatesOnLineBoundary(t *testing.T) {
	lines := []string{"aaaa\n", "bbbb\n", "cccc\n"}
	tests := []struct {
		name      string
		limit     int
		content   string
		end       int
		truncated bool
	}{
		{"everything fits", 100, "aaaa\nbbbb\ncccc\n", 12, false},
		{"exact fit", 15, "aaaa\nbbbb\ncccc\n", 12, false},
		{"cut after second line", 12, "aaaa\nbbbb\n", 11, true},
		{"cut after first line", 9, "aaaa\n", 10, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			content, end, truncated := takeLines(lines, 10, tc.limit)
			// end is the number of the last included line: first line is 10.
			wantEnd := 9 + strings.Count(tc.content, "\n")
			if content != tc.content || end != wantEnd || truncated != tc.truncated {
				t.Fatalf("got %q end=%d trunc=%v, want %q end=%d trunc=%v", content, end, truncated, tc.content, wantEnd, tc.truncated)
			}
		})
	}
	t.Run("single oversized line still makes progress", func(t *testing.T) {
		content, end, truncated := takeLines([]string{"日本語のとても長い行\n"}, 1, 7)
		if !truncated || end != 1 || content != "日本" {
			t.Fatalf("got %q end=%d trunc=%v", content, end, truncated)
		}
	})
}

func TestSplitLinesAndNthLine(t *testing.T) {
	if got := splitLines(""); got != nil {
		t.Errorf("empty text = %q", got)
	}
	if got := splitLines("a\nb\n"); !reflect.DeepEqual(got, []string{"a\n", "b\n"}) {
		t.Errorf("trailing newline = %q", got)
	}
	if got := splitLines("a\nb"); !reflect.DeepEqual(got, []string{"a\n", "b"}) {
		t.Errorf("no trailing newline = %q", got)
	}
	text := "first\r\nsecond\nthird"
	for n, want := range map[int]string{1: "first", 2: "second", 3: "third", 4: "", 0: ""} {
		if got := nthLine(text, n); got != want {
			t.Errorf("nthLine(%d) = %q, want %q", n, got, want)
		}
	}
	long := strings.Repeat("é", 400) // 800 bytes
	if got := nthLine(long, 1); len(got) > 500 || strings.ToValidUTF8(got, "") != got {
		t.Errorf("long line not cut cleanly: %d bytes", len(got))
	}
}

func TestLinkInner(t *testing.T) {
	tests := []struct {
		in     string
		inner  string
		isLink bool
	}{
		{"[[tomato]]", "tomato", true},
		{" [[dir/tomato#Care|care]] ", "dir/tomato#Care|care", true},
		{"![[photo.png]]", "photo.png", true},
		{"tomato", "tomato", false},
		{"notes/tomato.md", "notes/tomato.md", false},
		{"[[]]", "", true},
		{"[[unclosed", "[[unclosed", false},
	}
	for _, tc := range tests {
		inner, isLink := linkInner(tc.in)
		if inner != tc.inner || isLink != tc.isLink {
			t.Errorf("linkInner(%q) = %q, %v; want %q, %v", tc.in, inner, isLink, tc.inner, tc.isLink)
		}
	}
}

func TestLintInputFollowsSpaceRules(t *testing.T) {
	in := lintInput(testSpaces(t).All())
	if got := in.RequiredFields["codex-mem"]; !reflect.DeepEqual(got, []string{"kind", "summary"}) {
		t.Errorf("required fields = %v", in.RequiredFields)
	}
	if in.StaleDays["inbox"] != 30 || len(in.StaleDays) != 1 {
		t.Errorf("stale days = %v", in.StaleDays)
	}
	if in.GeneratedSpace != "generated" || !reflect.DeepEqual(in.Registered, []string{"generated/report/"}) {
		t.Errorf("generated space = %q %v", in.GeneratedSpace, in.Registered)
	}
}

func TestSpaceFilterDefaultsAndExplicitSelection(t *testing.T) {
	f := newFixture(t, nil)
	if got, err := f.svc.spaceFilter(nil, true); got != nil || err != nil {
		t.Errorf("empty with allIfEmpty = %v, %v; want nil set", got, err)
	}
	got, err := f.svc.spaceFilter(nil, false)
	if err != nil || got["inbox"] || got["generated"] || !got["codex-mem"] || !got["mine"] {
		t.Errorf("default search spaces = %v, %v (untrusted spaces must be opt-in)", got, err)
	}
	got, err = f.svc.spaceFilter([]string{"inbox"}, false)
	if err != nil || !got["inbox"] || len(got) != 1 {
		t.Errorf("explicit spaces = %v, %v", got, err)
	}
	_, err = f.svc.spaceFilter([]string{"nope"}, false)
	wantCode(t, err, api.CodeBadRequest)
}

func TestSearchAndGrepRejectBadInputBeforeTouchingTheIndex(t *testing.T) {
	f := newFixture(t, nil)
	ctx := asCaller("alice")
	_, err := f.svc.Search(ctx, api.SearchRequest{Query: " "})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Search(ctx, api.SearchRequest{Query: "x", Spaces: []string{"nope"}})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Grep(ctx, api.GrepRequest{Pattern: "("})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Ls(ctx, api.LsRequest{Spaces: []string{"nope"}})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Tags(ctx, api.TagsRequest{Spaces: []string{"nope"}})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Lint(ctx, api.LintRequest{Spaces: []string{"nope"}})
	wantCode(t, err, api.CodeBadRequest)
	_, err = f.svc.Resolve(ctx, api.ResolveRequest{Link: " "})
	wantCode(t, err, api.CodeBadRequest)
}

func TestReadRejectsBadRequestShapes(t *testing.T) {
	f := newFixture(t, nil)
	ctx := asCaller("alice")
	many := make([]string, 21)
	for i := range many {
		many[i] = "a.md"
	}
	tests := []struct {
		name string
		req  api.ReadRequest
	}{
		{"no paths", api.ReadRequest{}},
		{"too many paths", api.ReadRequest{Paths: many}},
		{"bad lines", api.ReadRequest{Paths: []string{"a.md"}, Lines: "x-y"}},
		{"lines with heading", api.ReadRequest{Paths: []string{"a.md"}, Lines: "1-2", Heading: "H"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.svc.Read(ctx, tc.req)
			wantCode(t, err, api.CodeBadRequest)
		})
	}
}

func TestApplyEnforcesSpacePolicyBeforeTheStore(t *testing.T) {
	flag := map[string]bool{"allow_mine": true}
	tests := []struct {
		name  string
		ops   []api.Op
		flags map[string]bool
		code  api.ErrorCode // "" = accepted
	}{
		{"authoritative space", []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}, nil, ""},
		{"root space", []api.Op{{Op: api.OpAppend, Path: "scratch.md", Text: "x"}}, nil, ""},
		{"personal space without flag", []api.Op{{Op: api.OpAppend, Path: "mine/a.md", Text: "x"}}, nil, api.CodeForbidden},
		{"personal space with false flag", []api.Op{{Op: api.OpAppend, Path: "mine/a.md", Text: "x"}}, map[string]bool{"allow_mine": false}, api.CodeForbidden},
		{"personal space with flag", []api.Op{{Op: api.OpAppend, Path: "mine/a.md", Text: "x"}}, flag, ""},
		{"personal space, case-insensitive prefix", []api.Op{{Op: api.OpAppend, Path: "Mine/a.md", Text: "x"}}, nil, api.CodeForbidden},
		{"deny space", []api.Op{{Op: api.OpWrite, Path: "archive/a.md", Content: "x"}}, flag, api.CodeForbidden},
		{"deny space remove", []api.Op{{Op: api.OpRemove, Path: "archive/a.md"}}, flag, api.CodeForbidden},
		{"registered generated dir", []api.Op{{Op: api.OpWrite, Path: "generated/report/r.md", Content: "x"}}, nil, ""},
		{"unregistered generated dir", []api.Op{{Op: api.OpWrite, Path: "generated/other/r.md", Content: "x"}}, nil, api.CodeForbidden},
		{"move into protected space", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: "mine/a.md"}}, nil, api.CodeForbidden},
		{"move out of protected space", []api.Op{{Op: api.OpMove, Path: "mine/a.md", To: "codex-mem/a.md"}}, nil, api.CodeForbidden},
		{"move within allowed space", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: "codex-mem/b.md"}}, nil, ""},
		{"move without destination", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md"}}, nil, api.CodeBadRequest},
		{"one bad op rejects the whole batch", []api.Op{
			{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"},
			{Op: api.OpAppend, Path: "mine/a.md", Text: "x"},
		}, nil, api.CodeForbidden},
		{"path traversal", []api.Op{{Op: api.OpWrite, Path: "codex-mem/../../etc/x.md", Content: "x"}}, nil, api.CodeBadRequest},
		{"absolute path", []api.Op{{Op: api.OpWrite, Path: "/etc/x.md", Content: "x"}}, nil, api.CodeBadRequest},
		{"hidden directory", []api.Op{{Op: api.OpWrite, Path: ".obsidian/app.md", Content: "x"}}, nil, api.CodeForbidden},
		{"git directory", []api.Op{{Op: api.OpWrite, Path: "codex-mem/.git/config", Content: "x"}}, nil, api.CodeForbidden},
		{"move destination traversal", []api.Op{{Op: api.OpMove, Path: "codex-mem/a.md", To: "../a.md"}}, nil, api.CodeBadRequest},
		{"empty path", []api.Op{{Op: api.OpWrite, Content: "x"}}, nil, api.CodeBadRequest},
		{"property set in authoritative space", []api.Op{{Op: api.OpPropSet, Path: "codex-mem/a.md", Name: "k", Value: "v"}}, nil, ""},
		{"property set in personal space without flag", []api.Op{{Op: api.OpPropSet, Path: "mine/a.md", Name: "k", Value: "v"}}, nil, api.CodeForbidden},
		{"property set in personal space with flag", []api.Op{{Op: api.OpPropSet, Path: "mine/a.md", Name: "k", Value: "v"}}, flag, ""},
		{"property remove in deny space", []api.Op{{Op: api.OpPropRemove, Path: "archive/a.md", Name: "k"}}, flag, api.CodeForbidden},
		{"task in authoritative space", []api.Op{{Op: api.OpTask, Path: "codex-mem/a.md", Line: 1, Status: "x"}}, nil, ""},
		{"task in personal space without flag", []api.Op{{Op: api.OpTask, Path: "mine/a.md", Line: 1, Status: "x"}}, nil, api.CodeForbidden},
		{"unknown op", []api.Op{{Op: "chmod", Path: "codex-mem/a.md"}}, nil, api.CodeBadRequest},
		{"no ops", nil, nil, api.CodeBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			_, err := f.svc.Apply(asCaller("alice"), api.ApplyRequest{Ops: tc.ops, Reason: "r", Flags: tc.flags})
			if tc.code == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			wantCode(t, err, tc.code)
			if f.store.calls != 0 || f.ix.scans != 0 {
				t.Errorf("a rejected request reached the store (%d) or rescanned (%d)", f.store.calls, f.ix.scans)
			}
		})
	}
}

func TestApplyTooManyOps(t *testing.T) {
	f := newFixture(t, nil)
	ops := make([]api.Op, maxApplyOps+1)
	for i := range ops {
		ops[i] = api.Op{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}
	}
	_, err := f.svc.Apply(asCaller("alice"), api.ApplyRequest{Ops: ops})
	wantCode(t, err, api.CodeBadRequest)
}

func TestApplyInReadOnlyModeIsRefused(t *testing.T) {
	f := newFixture(t, func(d *Deps) { d.ReadOnly = true })
	_, err := f.svc.Apply(asCaller("alice"), api.ApplyRequest{
		Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}})
	wantCode(t, err, api.CodeReadOnly)
	if f.store.calls != 0 {
		t.Error("store reached in read-only mode")
	}
}

func TestApplyPassesCleanPathsAndCallerToTheStoreThenRescans(t *testing.T) {
	var events []string
	f := newFixture(t, nil)
	f.store.events = &events
	f.ix.onScan = func() { events = append(events, "scan") }
	sha := "abc"
	req := api.ApplyRequest{
		Reason: "tidy",
		Ops: []api.Op{
			{Op: api.OpEdit, Path: "codex-mem//notes/./a.md", SHA256: &sha, Old: "x", New: "y"},
			{Op: api.OpMove, Path: "codex-mem/b.md", To: "codex-mem/sub/./c.md", SHA256: &sha},
		},
	}
	resp, err := f.svc.Apply(asCaller("alice"), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Commit != "abc123" {
		t.Errorf("response not passed through: %+v", resp)
	}
	if !reflect.DeepEqual(events, []string{"store", "scan"}) {
		t.Errorf("event order = %v, want the store write followed by a rescan", events)
	}
	wantRefresh := []string{"codex-mem/notes/a.md", "", "codex-mem/b.md", "codex-mem/sub/c.md"}
	if len(f.ix.refreshed) != 1 || !reflect.DeepEqual(f.ix.refreshed[0][:4], wantRefresh) {
		t.Errorf("refreshed paths = %v, want op sources and targets first (%v)", f.ix.refreshed, wantRefresh)
	}
	if f.store.caller != "alice" || f.store.req.Reason != "tidy" {
		t.Errorf("store saw caller %q reason %q", f.store.caller, f.store.req.Reason)
	}
	if got := f.store.req.Ops[0].Path; got != "codex-mem/notes/a.md" {
		t.Errorf("path not cleaned: %q", got)
	}
	if got := f.store.req.Ops[1].To; got != "codex-mem/sub/c.md" {
		t.Errorf("destination not cleaned: %q", got)
	}
	if req.Ops[0].Path != "codex-mem//notes/./a.md" {
		t.Error("the caller's request was mutated")
	}
}

func TestApplyStoreErrorsPropagateWithoutRescan(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code api.ErrorCode
	}{
		{"conflict", api.Errorf(api.CodeConflict, "sha256 mismatch"), api.CodeConflict},
		{"not found", api.Errorf(api.CodeNotFound, "missing"), api.CodeNotFound},
		{"plain error is masked", errors.New("fatal: /secret/path exploded"), api.CodeInternal},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.store.err = tc.err
			_, err := f.svc.Apply(asCaller("alice"), api.ApplyRequest{
				Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}})
			wantCode(t, err, tc.code)
			if strings.Contains(err.Error(), "/secret/path") {
				t.Error("internal detail leaked")
			}
			if f.ix.scans != 0 {
				t.Error("rescanned after a failed write")
			}
		})
	}
}

func TestApplySucceedsEvenIfTheRescanFails(t *testing.T) {
	f := newFixture(t, nil)
	f.ix.scanErr = errors.New("disk hiccup")
	_, err := f.svc.Apply(asCaller("alice"), api.ApplyRequest{
		Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}})
	if err != nil {
		t.Fatalf("a durable write must not be reported as failed: %v", err)
	}
	if f.ix.scans != 1 {
		t.Errorf("scans = %d", f.ix.scans)
	}
}

func TestApplyRecordsDenialAndWriteMetrics(t *testing.T) {
	f := newFixture(t, nil)
	ctx := asCaller("alice")
	_, _ = f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "mine/a.md", Text: "x"}}})
	_, _ = f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "../a.md", Text: "x"}}})
	_, _ = f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}})
	f.store.err = api.Errorf(api.CodeConflict, "stale")
	_, _ = f.svc.Apply(ctx, api.ApplyRequest{Ops: []api.Op{{Op: api.OpAppend, Path: "codex-mem/a.md", Text: "x"}}})

	w := httptest.NewRecorder()
	f.m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, want := range []string{
		`obs_srv_denied_total{caller="alice",op="append",reason="space_policy",space="mine"} 1`,
		`obs_srv_denied_total{caller="alice",op="append",reason="path",space=""} 1`,
		`obs_srv_write_total{caller="alice",op="append",result="ok"} 1`,
		`obs_srv_write_total{caller="alice",op="append",result="conflict"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}
