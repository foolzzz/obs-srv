package main

import (
	"bufio"
	"context"
	"fmt"
	"math/rand"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/foolzzz/obs-srv/pkg/api"
)

// corpus is what the read workers draw from.
type corpus struct {
	paths   []string // note paths
	words   []string // words from note titles, used for grep
	queries []string // search queries
}

// loadCorpus lists the vault and derives search queries and grep words.
func loadCorpus(ctx context.Context, c *api.Client, queriesFile string) (*corpus, error) {
	resp, err := c.Ls(ctx, api.LsRequest{})
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	cp := &corpus{}
	seen := map[string]bool{}
	for _, e := range resp.Entries {
		if !e.IsNote {
			continue
		}
		cp.paths = append(cp.paths, e.Path)
		for _, w := range titleWords(e.Title) {
			if !seen[strings.ToLower(w)] {
				seen[strings.ToLower(w)] = true
				cp.words = append(cp.words, w)
			}
		}
	}
	if len(cp.paths) == 0 {
		return nil, errNoSuchNote
	}
	if queriesFile != "" {
		cp.queries, err = readLines(queriesFile)
		if err != nil {
			return nil, err
		}
	}
	if len(cp.queries) == 0 {
		cp.queries = cp.words
	}
	if len(cp.words) == 0 {
		cp.words = []string{"the"}
	}
	if len(cp.queries) == 0 {
		cp.queries = cp.words
	}
	return cp, nil
}

func titleWords(title string) []string {
	return strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open queries file: %w", err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			out = append(out, line)
		}
	}
	return out, sc.Err()
}

func pickOf(r *rand.Rand, s []string) string { return s[r.Intn(len(s))] }

// doRead issues one read-side request and returns its error.
func doRead(ctx context.Context, c *api.Client, op string, cp *corpus, r *rand.Rand) error {
	var err error
	switch op {
	case "search":
		_, err = c.Search(ctx, api.SearchRequest{Query: pickOf(r, cp.queries), Limit: 10})
	case "read":
		_, err = c.Read(ctx, api.ReadRequest{Paths: []string{pickOf(r, cp.paths)}})
	case "backlinks":
		_, err = c.Backlinks(ctx, api.LinksRequest{Path: pickOf(r, cp.paths)})
	case "grep":
		_, err = c.Grep(ctx, api.GrepRequest{Pattern: regexp.QuoteMeta(pickOf(r, cp.words)), IgnoreCase: true})
	case "tasks":
		_, err = c.Tasks(ctx, api.TasksRequest{Status: "todo", Limit: 50})
	case "outline":
		_, err = c.Outline(ctx, api.OutlineRequest{Path: pickOf(r, cp.paths)})
	default:
		err = fmt.Errorf("unknown operation %q", op)
	}
	return err
}

// runReadLoad drives the weighted mix with n workers until ctx ends.
func runReadLoad(ctx context.Context, c *api.Client, cp *corpus, mix *picker, n int, seed int64) PhaseReport {
	rec := newRecorder()
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed + int64(w)))
			for ctx.Err() == nil {
				op := mix.pick(r)
				t0 := time.Now()
				err := doRead(ctx, c, op, cp, r)
				rec.observe(ctx, op, time.Since(t0), err)
			}
		}(w)
	}
	wg.Wait()
	pr := rec.summarize(readOps, time.Since(start))
	pr.Concurrency = n
	return pr
}
