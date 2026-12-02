package index

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type fileSpec struct {
	path, space, content string // content "" for a non-markdown file
}

// buildParity builds a full snapshot (with link resolution) from specs.
func buildParity(specs ...fileSpec) *Snapshot {
	var files []*File
	var notes []*Note
	for _, sp := range specs {
		f := File{Path: sp.path, Space: sp.space}
		if strings.HasSuffix(sp.path, ".md") {
			notes = append(notes, &Note{File: f, Parsed: ofm.Parse([]byte(sp.content)), Content: sp.content})
		}
		files = append(files, &f)
	}
	return Build(files, notes, time.Time{})
}

func TestOutline(t *testing.T) {
	s := buildParity(fileSpec{"a.md", "root", "intro\n# Top\n\n## Sub `x`\ntext\n### Deep\n"}, fileSpec{"b.md", "root", "no headings"})
	tests := []struct {
		name, path string
		want       []api.Heading
	}{
		{"nested headings", "a.md", []api.Heading{{Level: 1, Text: "Top", Line: 2}, {Level: 2, Text: "Sub `x`", Line: 4}, {Level: 3, Text: "Deep", Line: 6}}},
		{"no headings", "b.md", []api.Heading{}},
		{"unknown path", "zzz.md", []api.Heading{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.Outline(tt.path); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Outline(%q) = %+v, want %+v", tt.path, got, tt.want)
			}
		})
	}
}

func TestAliases(t *testing.T) {
	s := buildParity(
		fileSpec{"z/b.md", "z", "---\naliases: [beta, Alpha]\n---\n"},
		fileSpec{"z/a.md", "z", "---\naliases:\n  - alpha\n  - ' '\n---\n"},
		fileSpec{"y/c.md", "y", "---\nalias: Solo\n---\n"},
		fileSpec{"y/d.md", "y", "no frontmatter"},
	)
	tests := []struct {
		name   string
		spaces map[string]bool
		want   []api.AliasEntry
	}{
		{"all spaces sorted by lowercase alias then path", nil, []api.AliasEntry{
			al("Alpha", "z/b.md"), al("alpha", "z/a.md"), al("beta", "z/b.md"), al("Solo", "y/c.md")}},
		{"space filter", map[string]bool{"y": true}, []api.AliasEntry{al("Solo", "y/c.md")}},
		{"no match", map[string]bool{"nope": true}, []api.AliasEntry{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := s.Aliases(tt.spaces)
			// "Alpha" vs "alpha" tie on lowercase; the order among them is by spelling.
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Aliases = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func graphSnapshot() *Snapshot {
	return buildParity(
		fileSpec{"hub.md", "root", "[[leaf]] and ![[pic.png]] and [[hub]] and [[missing]]"},
		fileSpec{"leaf.md", "root", "no links"},
		fileSpec{"selfish.md", "root", "only [[selfish]] and [[nowhere]]"},
		fileSpec{"lonely.md", "root", "alone"},
		fileSpec{"other/embedder.md", "other", "![[pic.png]]"},
		fileSpec{"pic.png", "root", ""},
		fileSpec{"unused.png", "root", ""},
	)
}

func TestOrphans(t *testing.T) {
	s := graphSnapshot()
	tests := []struct {
		name   string
		spaces map[string]bool
		all    bool
		want   []string
	}{
		{"markdown only; self-links do not count", nil, false, []string{"hub.md", "lonely.md", "other/embedder.md", "selfish.md"}},
		{"with attachments; embeds count as links", nil, true, []string{"hub.md", "lonely.md", "other/embedder.md", "selfish.md", "unused.png"}},
		{"space filter", map[string]bool{"other": true}, false, []string{"other/embedder.md"}},
		{"empty space", map[string]bool{"none": true}, true, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.Orphans(tt.spaces, tt.all); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Orphans = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDeadends(t *testing.T) {
	s := graphSnapshot()
	tests := []struct {
		name   string
		spaces map[string]bool
		all    bool
		want   []string
	}{
		{"unresolved and self-links do not count", nil, false, []string{"leaf.md", "lonely.md", "selfish.md"}},
		{"embed counts as outgoing link", map[string]bool{"other": true}, false, []string{}},
		{"all adds non-markdown files", nil, true, []string{"leaf.md", "lonely.md", "pic.png", "selfish.md", "unused.png"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.Deadends(tt.spaces, tt.all); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Deadends = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFolders(t *testing.T) {
	s := buildParity(
		fileSpec{"root.md", "root", "x"},
		fileSpec{"a/b/c/deep.md", "root", "x"},
		fileSpec{"a/one.md", "root", "x"},
		fileSpec{"a/pic.png", "root", ""},
		fileSpec{"a-extra/two.md", "root", "x"},
		fileSpec{"inbox/clip.md", "inbox", "x"},
		fileSpec{".hidden/secret.md", "root", "x"},
	)
	spaceOf := func(folder string) string {
		if folder == "inbox" || strings.HasPrefix(folder, "inbox/") {
			return "inbox"
		}
		return "root"
	}
	fi := func(p string, files, notes int) api.FolderInfo {
		return api.FolderInfo{Path: p, Files: files, Notes: notes}
	}
	tests := []struct {
		name   string
		prefix string
		spaces map[string]bool
		want   []api.FolderInfo
	}{
		{"all folders; empty parents are listed", "", nil, []api.FolderInfo{
			fi("a", 2, 1), fi("a-extra", 1, 1), fi("a/b", 0, 0), fi("a/b/c", 1, 1), fi("inbox", 1, 1)}},
		{"slash prefix selects a subtree", "a/", nil, []api.FolderInfo{fi("a", 2, 1), fi("a/b", 0, 0), fi("a/b/c", 1, 1)}},
		{"plain prefix is a string prefix", "a", nil, []api.FolderInfo{fi("a", 2, 1), fi("a-extra", 1, 1), fi("a/b", 0, 0), fi("a/b/c", 1, 1)}},
		{"prefix is case-insensitive", "A/B", nil, []api.FolderInfo{fi("a/b", 0, 0), fi("a/b/c", 1, 1)}},
		{"space filter", "", map[string]bool{"inbox": true}, []api.FolderInfo{fi("inbox", 1, 1)}},
		{"no match", "zzz", nil, []api.FolderInfo{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.Folders(tt.prefix, tt.spaces, spaceOf); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Folders = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestProperties(t *testing.T) {
	s := buildParity(
		fileSpec{"a.md", "root", "---\ntitle: One\ncount: 3\nratio: 1.5\nflag: true\nwhen: 2026-02-03\ntags: [x]\nmeta:\n  k: v\nnothing:\n---\n"},
		fileSpec{"b.md", "root", "---\ntitle: 42\ncount: seven\nmeta:\n  1: one\n---\n"},
		fileSpec{"inbox/c.md", "inbox", "---\ntitle: Three\n---\n"},
		fileSpec{"d.md", "root", "no frontmatter"},
		fileSpec{"e.md", "root", "---\nbroken: [unclosed\n---\n"},
	)
	t.Run("types and counts", func(t *testing.T) {
		infos, values := s.Properties(nil, "")
		want := []api.PropertyInfo{
			pi("count", 2, []string{"number", "text"}),
			pi("flag", 1, []string{"boolean"}),
			pi("meta", 2, []string{"object"}),
			pi("nothing", 1, []string{"null"}),
			pi("ratio", 1, []string{"number"}),
			pi("tags", 1, []string{"list"}),
			pi("title", 3, []string{"number", "text"}),
			pi("when", 1, []string{"date"}),
		}
		if !reflect.DeepEqual(infos, want) || values != nil {
			t.Errorf("got %+v values=%v, want %+v", infos, values, want)
		}
	})
	t.Run("space filter", func(t *testing.T) {
		infos, _ := s.Properties(map[string]bool{"inbox": true}, "")
		if want := []api.PropertyInfo{pi("title", 1, []string{"text"})}; !reflect.DeepEqual(infos, want) {
			t.Errorf("got %+v, want %+v", infos, want)
		}
	})
	t.Run("values for one property sorted by path", func(t *testing.T) {
		_, values := s.Properties(nil, "title")
		want := []api.PropertyValue{pv("a.md", "One"), pv("b.md", 42), pv("inbox/c.md", "Three")}
		if !reflect.DeepEqual(values, want) {
			t.Errorf("got %+v, want %+v", values, want)
		}
	})
	t.Run("object values are JSON-safe", func(t *testing.T) {
		_, values := s.Properties(nil, "meta")
		want := []api.PropertyValue{pv("a.md", map[string]any{"k": "v"}), pv("b.md", map[string]any{"1": "one"})}
		if !reflect.DeepEqual(values, want) {
			t.Errorf("got %+v, want %+v", values, want)
		}
	})
	t.Run("unknown name has no values", func(t *testing.T) {
		if _, values := s.Properties(nil, "absent"); len(values) != 0 {
			t.Errorf("values = %+v", values)
		}
	})
}

func TestTasks(t *testing.T) {
	s := buildParity(
		fileSpec{"b.md", "root", "- [ ] b1\n- [x] b2\n"},
		fileSpec{"a/a.md", "root", "text\n- [/] a1\n- [ ] a2\n"},
		fileSpec{"inbox/c.md", "inbox", "- [ ] c1\n"},
	)
	tk := func(p string, line int, st, text string) api.Task {
		return api.Task{Path: p, Line: line, Status: st, Done: st != " ", Text: text}
	}
	tests := []struct {
		name      string
		req       api.TasksRequest
		spaces    map[string]bool
		want      []api.Task
		total     int
		truncated bool
		wantErr   bool
	}{
		{"all sorted by path then line", api.TasksRequest{}, nil,
			[]api.Task{tk("a/a.md", 2, "/", "a1"), tk("a/a.md", 3, " ", "a2"), tk("b.md", 1, " ", "b1"), tk("b.md", 2, "x", "b2"), tk("inbox/c.md", 1, " ", "c1")}, 5, false, false},
		{"todo", api.TasksRequest{Status: "todo"}, nil,
			[]api.Task{tk("a/a.md", 3, " ", "a2"), tk("b.md", 1, " ", "b1"), tk("inbox/c.md", 1, " ", "c1")}, 3, false, false},
		{"done includes custom statuses", api.TasksRequest{Status: "done"}, nil,
			[]api.Task{tk("a/a.md", 2, "/", "a1"), tk("b.md", 2, "x", "b2")}, 2, false, false},
		{"glob", api.TasksRequest{PathGlob: "a/**"}, nil,
			[]api.Task{tk("a/a.md", 2, "/", "a1"), tk("a/a.md", 3, " ", "a2")}, 2, false, false},
		{"space", api.TasksRequest{}, map[string]bool{"inbox": true},
			[]api.Task{tk("inbox/c.md", 1, " ", "c1")}, 1, false, false},
		{"limit truncates and keeps total", api.TasksRequest{Limit: 2}, nil,
			[]api.Task{tk("a/a.md", 2, "/", "a1"), tk("a/a.md", 3, " ", "a2")}, 5, true, false},
		{"limit equal to count is not truncated", api.TasksRequest{Limit: 5}, nil, nil, 5, false, false},
		{"invalid glob", api.TasksRequest{PathGlob: "[a"}, nil, nil, 0, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Tasks(tt.req, tt.spaces)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if !api.IsCode(err, api.CodeBadRequest) {
					t.Errorf("err = %v, want bad_request", err)
				}
				return
			}
			if tt.want != nil && !reflect.DeepEqual(got.Tasks, tt.want) {
				t.Errorf("tasks = %+v, want %+v", got.Tasks, tt.want)
			}
			if got.Total != tt.total || got.Truncated != tt.truncated {
				t.Errorf("total=%d truncated=%v, want %d %v", got.Total, got.Truncated, tt.total, tt.truncated)
			}
		})
	}
}

func TestSuspiciousTagReason(t *testing.T) {
	tests := []struct{ tag, want string }{
		{"1234）done", "contains CJK punctuation"},
		{"foo，bar", "contains CJK punctuation"},
		{"abc。", "contains CJK punctuation"},
		{"x！", "contains CJK punctuation"},
		{"123", "looks like an issue or PR number"},
		{"4567abc", "looks like an issue or PR number"},
		{"12", ""},
		{"1a2345", ""},
		{"a123", ""},
		{"中文标签", ""},
		{"project/alpha", ""},
	}
	for _, tt := range tests {
		t.Run(tt.tag, func(t *testing.T) {
			if got := suspiciousTagReason(tt.tag); got != tt.want {
				t.Errorf("suspiciousTagReason(%q) = %q, want %q", tt.tag, got, tt.want)
			}
		})
	}
}

func TestLintSuspiciousTags(t *testing.T) {
	s := buildParity(
		fileSpec{"b.md", "root", "see #Fix1234）ok and #123x and #fine"},
		fileSpec{"a.md", "root", "---\ntags: [\"123\", good]\n---\nagain #fix1234）ok"},
		fileSpec{"inbox/c.md", "inbox", "#999a"},
	)
	t.Run("grouped case-insensitively and sorted", func(t *testing.T) {
		got := s.Lint(LintInput{}, nil, time.Time{}).SuspiciousTags
		want := []api.SuspiciousTag{
			{Tag: "123", Paths: []string{"a.md"}, Reason: "looks like an issue or PR number"},
			{Tag: "123x", Paths: []string{"b.md"}, Reason: "looks like an issue or PR number"},
			{Tag: "999a", Paths: []string{"inbox/c.md"}, Reason: "looks like an issue or PR number"},
			{Tag: "fix1234）ok", Paths: []string{"a.md", "b.md"}, Reason: "contains CJK punctuation"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
	t.Run("space filter", func(t *testing.T) {
		got := s.Lint(LintInput{}, map[string]bool{"inbox": true}, time.Time{}).SuspiciousTags
		if len(got) != 1 || got[0].Tag != "999a" {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("empty result is a non-nil slice", func(t *testing.T) {
		got := s.Lint(LintInput{}, map[string]bool{"none": true}, time.Time{}).SuspiciousTags
		if got == nil || len(got) != 0 {
			t.Errorf("got %#v", got)
		}
	})
}

func TestParityQueriesOnSampleVault(t *testing.T) {
	snap := newTestIndex(t, sampleVault).Current()
	t.Run("tasks in sample note", func(t *testing.T) {
		got, err := snap.Tasks(api.TasksRequest{PathGlob: "mine/chores.md"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, tk := range got.Tasks {
			texts = append(texts, tk.Status+":"+tk.Text)
		}
		want := []string{" :Repot the basil", "x:Buy compost", "/:Sort seed packets", " :Quoted reminder", "-:Cancelled errand", " :Water the ferns"}
		if !reflect.DeepEqual(texts, want) {
			t.Errorf("tasks = %q, want %q", texts, want)
		}
	})
	t.Run("properties of sample note", func(t *testing.T) {
		infos, values := snap.Properties(nil, "priority")
		var found bool
		for _, p := range infos {
			if p.Name == "priority" {
				found = true
				if p.Count != 1 || !reflect.DeepEqual(p.Types, []string{"number"}) {
					t.Errorf("priority = %+v", p)
				}
			}
		}
		if !found || len(values) != 1 || values[0].Path != "mine/chores.md" || values[0].Value != 2 {
			t.Errorf("found=%v values=%+v", found, values)
		}
	})
	t.Run("suspicious tag in sample note", func(t *testing.T) {
		var found bool
		for _, st := range snap.Lint(LintInput{}, nil, time.Now()).SuspiciousTags {
			if strings.HasPrefix(st.Tag, "1234") && st.Reason == "contains CJK punctuation" && reflect.DeepEqual(st.Paths, []string{"mine/chores.md"}) {
				found = true
			}
		}
		if !found {
			t.Error("tag from mine/chores.md not reported")
		}
	})
	t.Run("orphans and deadends cover sample vault", func(t *testing.T) {
		if got := snap.Orphans(nil, false); !contains(got, "generated/stray/orphan.md") || contains(got, "codex-mem/topic/soil.md") {
			t.Errorf("orphans = %v", got)
		}
		if got := snap.Deadends(nil, true); !contains(got, "img/leaf.png") {
			t.Errorf("deadends = %v", got)
		}
	})
	t.Run("folders and aliases", func(t *testing.T) {
		var got []string
		for _, f := range snap.Folders("codex-mem/", nil, func(string) string { return "codex-mem" }) {
			got = append(got, f.Path)
		}
		if !contains(got, "codex-mem/topic") || !contains(got, "codex-mem/记忆") || contains(got, "mine") {
			t.Errorf("folders = %v", got)
		}
		if len(snap.Aliases(nil)) == 0 {
			t.Error("no aliases in sample vault")
		}
	})
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func al(alias, path string) api.AliasEntry { return api.AliasEntry{Alias: alias, Path: path} }
func pi(name string, count int, types []string) api.PropertyInfo {
	return api.PropertyInfo{Name: name, Count: count, Types: types}
}
func pv(path string, v any) api.PropertyValue { return api.PropertyValue{Path: path, Value: v} }
