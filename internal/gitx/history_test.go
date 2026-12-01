package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidCommit(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"4 hex lower", "abcd", true},
		{"7 hex mixed", "a1B2c3D", true},
		{"40 hex full", strings.Repeat("0123456789abcdef", 2) + "01234567", true},
		{"empty", "", false},
		{"too short", "abc", false},
		{"too long", strings.Repeat("a", 41), false},
		{"non hex", "abcg", false},
		{"option injection", "--output=x", false},
		{"symbolic head", "HEAD", false},
		{"head tilde", "HEAD~1", false},
		{"range syntax", "abcd..ef01", false},
		{"whitespace", "abcd ", false},
		{"dash prefix", "-abcd", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidCommit(tc.in); got != tc.want {
				t.Errorf("ValidCommit(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestFileLogFollowsLifecycleAndRenames(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)

	// Unborn repository returns empty history without error.
	if es, err := g.FileLog(ctx, "recipes/soup.md", 20); err != nil || len(es) != 0 {
		t.Fatalf("unborn FileLog = %v, %v", es, err)
	}

	base := strings.Join([]string{
		"# Tomato Soup",
		"roast the tomatoes slowly",
		"add garlic and basil",
		"simmer for twenty minutes",
		"blend until smooth",
		"serve with crusty bread",
	}, "\n") + "\n"

	write(t, g, "recipes/old soup.md", base)
	c1, err := g.Commit(ctx, []string{"recipes/old soup.md"}, "alice", "add soup recipe")
	if err != nil {
		t.Fatal(err)
	}

	v2 := base + "top with olive oil\n"
	write(t, g, "recipes/old soup.md", v2)
	c2, err := g.Commit(ctx, []string{"recipes/old soup.md"}, "alice", "add olive oil")
	if err != nil {
		t.Fatal(err)
	}

	// Rename with a small edit so git emits a partial rename score (e.g. R085).
	v3 := v2 + "season with black pepper\n"
	if err := os.Remove(filepath.Join(g.Root, "recipes", "old soup.md")); err != nil {
		t.Fatal(err)
	}
	write(t, g, "recipes/番茄汤.md", v3)
	c3, err := g.Commit(ctx, []string{"recipes/old soup.md", "recipes/番茄汤.md"}, "bob", "rename to Chinese title")
	if err != nil {
		t.Fatal(err)
	}

	v4 := v3 + "garnish with fresh basil\n"
	write(t, g, "recipes/番茄汤.md", v4)
	c4, err := g.Commit(ctx, []string{"recipes/番茄汤.md"}, "bob", "add garnish")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(g.Root, "recipes", "番茄汤.md")); err != nil {
		t.Fatal(err)
	}
	c5, err := g.Commit(ctx, []string{"recipes/番茄汤.md"}, "carol", "remove seasonal recipe")
	if err != nil {
		t.Fatal(err)
	}

	entries, err := g.FileLog(ctx, "recipes/番茄汤.md", 20)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		hash    string
		author  string
		subject string
		change  string
		path    string
		oldPath string
	}{
		{c5, "carol", "remove seasonal recipe", "D", "recipes/番茄汤.md", ""},
		{c4, "bob", "add garnish", "M", "recipes/番茄汤.md", ""},
		{c3, "bob", "rename to Chinese title", "R", "recipes/番茄汤.md", "recipes/old soup.md"},
		{c2, "alice", "add olive oil", "M", "recipes/old soup.md", ""},
		{c1, "alice", "add soup recipe", "A", "recipes/old soup.md", ""},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(entries), len(want), entries)
	}
	for i, w := range want {
		e := entries[i]
		if e.Hash != w.hash || e.Author != w.author || e.Subject != w.subject ||
			e.Change != w.change || e.Path != w.path || e.OldPath != w.oldPath || e.Time.IsZero() {
			t.Errorf("entry[%d] = %+v, want %+v", i, e, w)
		}
	}

	// Limit is respected.
	limited, err := g.FileLog(ctx, "recipes/番茄汤.md", 2)
	if err != nil || len(limited) != 2 || limited[0].Hash != c5 || limited[1].Hash != c4 {
		t.Fatalf("limited = %+v, err = %v", limited, err)
	}

	// Non-existent path yields empty slice without error.
	none, err := g.FileLog(ctx, "recipes/missing.md", 20)
	if err != nil || len(none) != 0 {
		t.Fatalf("missing path = %+v, err = %v", none, err)
	}
}

func TestShowAtBeforeAndAfterRenameAndErrors(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)

	// Leading and trailing whitespace must be preserved verbatim.
	v1 := "  first draft\n\n"
	write(t, g, "garden/herbs.md", v1)
	c1, err := g.Commit(ctx, []string{"garden/herbs.md"}, "alice", "add herbs")
	if err != nil {
		t.Fatal(err)
	}

	v2 := "  first draft\n\nbasil and thyme\n"
	if err := os.Remove(filepath.Join(g.Root, "garden", "herbs.md")); err != nil {
		t.Fatal(err)
	}
	write(t, g, "garden/kitchen-herbs.md", v2)
	c2, err := g.Commit(ctx, []string{"garden/herbs.md", "garden/kitchen-herbs.md"}, "bob", "rename herbs")
	if err != nil {
		t.Fatal(err)
	}

	// Read at c1 using old path and abbreviated commit hash.
	got, ok, err := g.ShowAt(ctx, c1[:8], "garden/herbs.md")
	if err != nil || !ok || string(got) != v1 {
		t.Fatalf("ShowAt(c1, old) = %q ok=%v err=%v, want %q", got, ok, err, v1)
	}

	// New path does not exist at c1.
	if _, ok, err := g.ShowAt(ctx, c1, "garden/kitchen-herbs.md"); err != nil || ok {
		t.Fatalf("ShowAt(c1, new) = ok=%v err=%v, want ok=false err=nil", ok, err)
	}

	// Read at c2 using new path.
	got, ok, err = g.ShowAt(ctx, c2, "garden/kitchen-herbs.md")
	if err != nil || !ok || string(got) != v2 {
		t.Fatalf("ShowAt(c2, new) = %q ok=%v err=%v, want %q", got, ok, err, v2)
	}

	// Directory (tree object) returns ok=false.
	if _, ok, err := g.ShowAt(ctx, c2, "garden"); err != nil || ok {
		t.Fatalf("ShowAt(c2, dir) = ok=%v err=%v, want ok=false err=nil", ok, err)
	}

	// Unknown commit returns ErrUnknownCommit.
	if _, _, err := g.ShowAt(ctx, "deadbeef", "garden/kitchen-herbs.md"); !errors.Is(err, ErrUnknownCommit) {
		t.Fatalf("ShowAt(unknown) err = %v, want ErrUnknownCommit", err)
	}

	// Invalid commit strings are rejected before calling git.
	for _, bad := range []string{"--output=x", "HEAD~1", "abc", strings.Repeat("a", 41)} {
		if _, _, err := g.ShowAt(ctx, bad, "garden/kitchen-herbs.md"); !errors.Is(err, ErrInvalidCommit) {
			t.Errorf("ShowAt(%q) err = %v, want ErrInvalidCommit", bad, err)
		}
	}
}

func TestDiffFileBetweenCommitsAndWorkTree(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)

	write(t, g, "trips/kyoto.md", "day 1: temple walk\n")
	c1, err := g.Commit(ctx, []string{"trips/kyoto.md"}, "alice", "start plan")
	if err != nil {
		t.Fatal(err)
	}

	write(t, g, "trips/kyoto.md", "day 1: temple walk\nday 2: tea house\n")
	c2, err := g.Commit(ctx, []string{"trips/kyoto.md"}, "alice", "add day 2")
	if err != nil {
		t.Fatal(err)
	}

	// Diff between two commits.
	diff, err := g.DiffFile(ctx, c1, c2, "trips/kyoto.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+day 2: tea house") {
		t.Fatalf("diff c1..c2 = %q", diff)
	}

	// Identical commits produce empty diff.
	empty, err := g.DiffFile(ctx, c2, c2, "trips/kyoto.md")
	if err != nil || empty != "" {
		t.Fatalf("same commit diff = %q, %v", empty, err)
	}

	// Diff against work tree (to == "") picks up uncommitted edit.
	write(t, g, "trips/kyoto.md", "day 1: temple walk\nday 2: tea house\nday 3: garden\n")
	wtDiff, err := g.DiffFile(ctx, c1, "", "trips/kyoto.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wtDiff, "+day 2: tea house") || !strings.Contains(wtDiff, "+day 3: garden") {
		t.Fatalf("work tree diff = %q", wtDiff)
	}

	// Invalid commit strings are rejected.
	for _, bad := range []string{"--output=x", "HEAD~1", "ab", strings.Repeat("f", 41)} {
		if _, err := g.DiffFile(ctx, bad, c2, "trips/kyoto.md"); !errors.Is(err, ErrInvalidCommit) {
			t.Errorf("DiffFile(from=%q) err = %v, want ErrInvalidCommit", bad, err)
		}
		if _, err := g.DiffFile(ctx, c1, bad, "trips/kyoto.md"); !errors.Is(err, ErrInvalidCommit) {
			t.Errorf("DiffFile(to=%q) err = %v, want ErrInvalidCommit", bad, err)
		}
	}

	// Unknown commits return ErrUnknownCommit.
	if _, err := g.DiffFile(ctx, "deadbeef", c2, "trips/kyoto.md"); !errors.Is(err, ErrUnknownCommit) {
		t.Errorf("DiffFile(unknown from) err = %v, want ErrUnknownCommit", err)
	}
	if _, err := g.DiffFile(ctx, c1, "deadbeef", "trips/kyoto.md"); !errors.Is(err, ErrUnknownCommit) {
		t.Errorf("DiffFile(unknown to) err = %v, want ErrUnknownCommit", err)
	}
}

func TestResolveCommit(t *testing.T) {
	ctx := context.Background()
	g := newRepo(t)
	write(t, g, "notes/a.md", "hello\n")
	c1, err := g.Commit(ctx, []string{"notes/a.md"}, "alice", "init")
	if err != nil {
		t.Fatal(err)
	}

	got, err := g.ResolveCommit(ctx, c1[:7])
	if err != nil || got != c1 {
		t.Fatalf("ResolveCommit(%q) = %q, %v; want %q", c1[:7], got, err, c1)
	}

	// A blob hash is not a commit.
	blob, err := g.Run(ctx, "rev-parse", c1+":notes/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ResolveCommit(ctx, blob); !errors.Is(err, ErrUnknownCommit) {
		t.Fatalf("ResolveCommit(blob) err = %v, want ErrUnknownCommit", err)
	}

	if _, err := g.ResolveCommit(ctx, "deadbeef"); !errors.Is(err, ErrUnknownCommit) {
		t.Fatalf("ResolveCommit(unknown) err = %v, want ErrUnknownCommit", err)
	}
	if _, err := g.ResolveCommit(ctx, "--output=x"); !errors.Is(err, ErrInvalidCommit) {
		t.Fatalf("ResolveCommit(bad) err = %v, want ErrInvalidCommit", err)
	}
}
