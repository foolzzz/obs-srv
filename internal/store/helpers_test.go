package store

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/index"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/space"
	"github.com/foolzzz/obs-srv/pkg/api"
)

type env struct {
	t      *testing.T
	root   string
	st     *Store
	git    *gitx.Git
	snap   *index.Snapshot
	spaces *space.Set
}

// newEnv creates a vault with the given files, initialises the store and
// returns the environment. Files are written before Init, so tracked-space
// files land in the initial import commit.
func newEnv(t *testing.T, files map[string]string, opts ...Options) *env {
	t.Helper()
	return newEnvSpaces(t, files, space.Default(), opts...)
}

func newEnvSpaces(t *testing.T, files map[string]string, spaces []space.Space, opts ...Options) *env {
	t.Helper()
	root := filepath.Join(t.TempDir(), "vault")
	for p, c := range files {
		writeFile(t, root, p, c)
	}
	zs, err := space.NewSet(spaces)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root, spaces: zs, git: gitx.New(root)}
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	e.st = New(root, zs, e.git, func() *index.Snapshot { return e.snap }, o)
	if err := e.st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) read(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *env) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(rel)))
	return err == nil
}

func (e *env) sha(rel string) string { return shaHex([]byte(e.read(rel))) }

func (e *env) head() string {
	h, err := e.git.Head(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return h
}

func (e *env) gitRun(args ...string) string {
	e.t.Helper()
	out, err := e.git.Run(context.Background(), args...)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) apply(caller, reason string, ops ...api.Op) (api.ApplyResponse, error) {
	return e.st.Apply(context.Background(), caller, api.ApplyRequest{Ops: ops, Reason: reason})
}

func (e *env) mustApply(caller, reason string, ops ...api.Op) api.ApplyResponse {
	e.t.Helper()
	r, err := e.apply(caller, reason, ops...)
	if err != nil {
		e.t.Fatalf("apply: %v", err)
	}
	return r
}

func ptr(s string) *string { return &s }

var linkRe = regexp.MustCompile(`!?\[\[([^\]]*)\]\]`)

// buildSnap scans the vault on disk and resolves wikilinks by exact path or
// unique base name, mimicking what the real index provides to the store.
func (e *env) buildSnap() *index.Snapshot {
	e.t.Helper()
	s := &index.Snapshot{
		Files: map[string]*index.File{}, Notes: map[string]*index.Note{},
		Out: map[string][]index.ResolvedLink{}, In: map[string][]index.ResolvedLink{},
		Lower: map[string]string{},
	}
	_ = filepath.WalkDir(e.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != e.root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(e.root, p)
		rel = filepath.ToSlash(rel)
		data, _ := os.ReadFile(p)
		f := index.File{Path: rel, Space: e.spaces.Of(rel).Name, Size: int64(len(data)), SHA256: shaHex(data)}
		s.Files[rel] = &f
		s.Lower[strings.ToLower(rel)] = rel
		if strings.HasSuffix(rel, ".md") {
			s.Notes[rel] = &index.Note{File: f, Content: string(data)}
		}
		return nil
	})
	byBase := map[string][]string{}
	for p := range s.Notes {
		k := baseKey(p)
		byBase[k] = append(byBase[k], p)
	}
	resolve := func(target string) (string, bool) {
		if _, ok := s.Notes[target+".md"]; ok {
			return target + ".md", true
		}
		if c := byBase[target]; len(c) == 1 {
			return c[0], true
		}
		return "", false
	}
	for src, n := range s.Notes {
		for _, m := range linkRe.FindAllStringSubmatchIndex(n.Content, -1) {
			raw := n.Content[m[0]:m[1]]
			inner := n.Content[m[2]:m[3]]
			l := ofm.Link{Start: m[0], End: m[1], Raw: raw, Embed: strings.HasPrefix(raw, "!")}
			if i := strings.Index(inner, `\|`); i >= 0 {
				l.EscapedPipe, l.Alias, inner = true, inner[i+2:], inner[:i]
			} else if i := strings.Index(inner, "|"); i >= 0 {
				l.Alias, inner = inner[i+1:], inner[:i]
			}
			if i := strings.Index(inner, "#"); i >= 0 {
				l.Fragment, inner = inner[i+1:], inner[:i]
			}
			l.Target = inner
			rl := index.ResolvedLink{Link: l, Source: src}
			if tp, ok := resolve(inner); ok {
				rl.Resolution = index.Resolution{Kind: index.Resolved, Path: tp}
				s.In[tp] = append(s.In[tp], rl)
			} else {
				rl.Resolution = index.Resolution{Kind: index.Unresolved}
			}
			s.Out[src] = append(s.Out[src], rl)
		}
	}
	return s
}
