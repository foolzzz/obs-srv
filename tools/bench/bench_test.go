package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foolzzz/obs-srv/pkg/api"
)

func TestParseMix(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantErr bool
		names   []string
		total   int
	}{
		{"default", defaultMix, false, []string{"search", "read", "backlinks", "grep", "tasks", "outline"}, 100},
		{"spaces and zero weight dropped", " search = 3 , read=0, grep=1 ", false, []string{"search", "grep"}, 4},
		{"unknown op", "search=1,frobnicate=2", true, nil, 0},
		{"missing weight", "search", true, nil, 0},
		{"negative weight", "search=-1", true, nil, 0},
		{"non numeric weight", "search=x", true, nil, 0},
		{"duplicate", "search=1,search=2", true, nil, 0},
		{"all zero", "search=0", true, nil, 0},
		{"empty", "", true, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := parseMix(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if strings.Join(p.names, ",") != strings.Join(tt.names, ",") || p.total != tt.total {
				t.Errorf("got names %v total %d, want %v %d", p.names, p.total, tt.names, tt.total)
			}
		})
	}
}

func TestPickerFollowsWeights(t *testing.T) {
	p, err := parseMix("search=3,read=1")
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	counts := map[string]int{}
	const n = 20000
	for i := 0; i < n; i++ {
		counts[p.pick(r)]++
	}
	if got := float64(counts["search"]) / n; got < 0.72 || got > 0.78 {
		t.Errorf("search share = %.3f, want about 0.75", got)
	}
}

func TestPercentile(t *testing.T) {
	d := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	ten := []time.Duration{d(1), d(2), d(3), d(4), d(5), d(6), d(7), d(8), d(9), d(10)}
	tests := []struct {
		name string
		in   []time.Duration
		p    float64
		want time.Duration
	}{
		{"empty", nil, 50, 0},
		{"single", []time.Duration{d(7)}, 99, d(7)},
		{"p50 of ten", ten, 50, d(5)},
		{"p90 of ten", ten, 90, d(9)},
		{"p99 of ten", ten, 99, d(10)},
		{"p0 clamps to first", ten, 0, d(1)},
		{"p100 is max", ten, 100, d(10)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := percentile(tt.in, tt.p); got != tt.want {
				t.Errorf("got %v want %v", got, tt.want)
			}
		})
	}
}

func TestSummarizeCountsAndPercentiles(t *testing.T) {
	rec := newRecorder()
	ctx := context.Background()
	for i := 1; i <= 100; i++ {
		rec.observe(ctx, "read", time.Duration(i)*time.Millisecond, nil)
	}
	rec.observe(ctx, "read", 0, api.Errorf(api.CodeConflict, "stale"))
	rec.observe(ctx, "read", 0, api.Errorf(api.CodeInternal, "boom"))
	rec.observe(ctx, "read", 0, api.Errorf(api.CodeInternal, "boom"))

	pr := rec.summarize([]string{"read", "absent"}, 10*time.Second)
	if len(pr.Ops) != 1 {
		t.Fatalf("rows = %d, want 1 (ops without samples are omitted)", len(pr.Ops))
	}
	o := pr.Ops[0]
	if o.Count != 103 || o.Errors != 2 || o.Conflicts != 1 {
		t.Errorf("count/errors/conflicts = %d/%d/%d", o.Count, o.Errors, o.Conflicts)
	}
	if o.P50 != 50 || o.P90 != 90 || o.P99 != 99 || o.Max != 100 {
		t.Errorf("percentiles = %v %v %v max %v", o.P50, o.P90, o.P99, o.Max)
	}
	if o.QPS != 10.3 || pr.OverallQPS != 10.3 {
		t.Errorf("qps = %v overall %v", o.QPS, pr.OverallQPS)
	}
	if len(pr.ErrorSamples) != 1 {
		t.Errorf("duplicate error messages should collapse, got %v", pr.ErrorSamples)
	}
}

func TestObserveDropsFailuresAfterContextEnds(t *testing.T) {
	rec := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec.observe(ctx, "read", 0, context.Canceled)
	rec.observe(ctx, "read", time.Millisecond, nil)
	pr := rec.summarize([]string{"read"}, time.Second)
	if o := pr.Ops[0]; o.Count != 1 || o.Errors != 0 {
		t.Errorf("got count %d errors %d, want the success kept and the cancel dropped", o.Count, o.Errors)
	}
}

func TestNormalizeURLAndWriteURLRefusal(t *testing.T) {
	base := options{url: "http://127.0.0.1:8080", tokenFile: "t", concurrency: 1, writeConcurrency: 1,
		duration: time.Second, writeDuration: time.Second, mix: defaultMix}
	tests := []struct {
		name     string
		writeURL string
		wantErr  bool
	}{
		{"none", "", false},
		{"different port", "http://127.0.0.1:18096", false},
		{"identical", "http://127.0.0.1:8080", true},
		{"trailing slash", "http://127.0.0.1:8080/", true},
		{"localhost alias", "http://localhost:8080", true},
		{"case differs", "HTTP://127.0.0.1:8080", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := base
			o.writeURL = tt.writeURL
			err := validate(o)
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestRunRefusesSameWriteURLBeforeAnyRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	tok := writeToken(t)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"--url", srv.URL, "--token-file", tok, "--write-url", srv.URL}, &out, &errb)
	if code != 2 || hits.Load() != 0 || !strings.Contains(errb.String(), "must not equal") {
		t.Errorf("code %d hits %d stderr %q", code, hits.Load(), errb.String())
	}
}

// fakeServer is a minimal in-memory obs-srv: enough of ls/read/search/... and
// apply (append, edit with sha check) to exercise both load generators.
type fakeServer struct {
	mu        sync.Mutex
	notes     map[string]string
	conflicts int // next N edit requests answer 409 regardless of sha
	hide      bool
	applies   []api.Op
	sawAuth   atomic.Bool
}

func (f *fakeServer) appliedOps() []api.Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]api.Op(nil), f.applies...)
}

func (f *fakeServer) note(p string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.notes[p]
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func newFake() *fakeServer {
	return &fakeServer{notes: map[string]string{
		"codex-mem/gardening.md": "# Gardening\n- [ ] water tomatoes\n",
		"codex-mem/cooking.md":   "# Cooking\nsoup\n",
		"mine/旅行 notes.md":       "# 旅行\n",
	}}
}

func (f *fakeServer) handler() http.Handler {
	writeErr := func(w http.ResponseWriter, code api.ErrorCode, msg string) {
		w.WriteHeader(code.HTTPStatus())
		_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: api.Errorf(code, "%s", msg)})
	}
	meta := func(p string) api.NoteMeta {
		space, _, _ := strings.Cut(p, "/")
		title := strings.TrimSuffix(filepath.Base(p), ".md")
		return api.NoteMeta{Path: p, Space: space, Title: title, SHA256: sum(f.notes[p]), IsNote: true}
	}
	mux := http.NewServeMux()
	enc := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc(api.PathStatus, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer secret" {
			f.sawAuth.Store(true)
		}
		enc(w, api.StatusResponse{Version: "fake"})
	})
	mux.HandleFunc(api.PathLs, func(w http.ResponseWriter, r *http.Request) {
		var req api.LsRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		var resp api.LsResponse
		for p := range f.notes {
			m := meta(p)
			if len(req.Spaces) == 0 || req.Spaces[0] == m.Space {
				resp.Entries = append(resp.Entries, m)
			}
		}
		enc(w, resp)
	})
	mux.HandleFunc(api.PathRead, func(w http.ResponseWriter, r *http.Request) {
		var req api.ReadRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		c, ok := f.notes[req.Paths[0]]
		if !ok {
			writeErr(w, api.CodeNotFound, "nope")
			return
		}
		rr := api.ReadResult{NoteMeta: meta(req.Paths[0]), Content: c}
		if f.hide {
			rr.SHA256, rr.Content = "stale", "stale"
		}
		enc(w, api.ReadResponse{Results: []api.ReadResult{rr}})
	})
	mux.HandleFunc(api.PathSearch, func(w http.ResponseWriter, r *http.Request) { enc(w, api.SearchResponse{}) })
	mux.HandleFunc(api.PathGrep, func(w http.ResponseWriter, r *http.Request) { enc(w, api.GrepResponse{}) })
	mux.HandleFunc(api.PathBacklinks, func(w http.ResponseWriter, r *http.Request) { enc(w, api.LinksResponse{}) })
	mux.HandleFunc(api.PathTasks, func(w http.ResponseWriter, r *http.Request) { enc(w, api.TasksResponse{}) })
	mux.HandleFunc(api.PathOutline, func(w http.ResponseWriter, r *http.Request) { enc(w, api.OutlineResponse{}) })
	mux.HandleFunc(api.PathApply, func(w http.ResponseWriter, r *http.Request) {
		var req api.ApplyRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		op := req.Ops[0]
		f.applies = append(f.applies, op)
		cur, ok := f.notes[op.Path]
		if !ok {
			writeErr(w, api.CodeNotFound, "nope")
			return
		}
		switch op.Op {
		case api.OpAppend:
			f.notes[op.Path] = cur + op.Text + "\n"
		case api.OpEdit:
			if f.conflicts > 0 {
				f.conflicts--
				writeErr(w, api.CodeConflict, "sha mismatch")
				return
			}
			if op.SHA256 == nil || *op.SHA256 != sum(cur) {
				writeErr(w, api.CodeConflict, "sha mismatch")
				return
			}
			if strings.Count(cur, op.Old) != 1 {
				writeErr(w, api.CodeBadRequest, "old must occur once")
				return
			}
			f.notes[op.Path] = strings.Replace(cur, op.Old, op.New, 1)
		}
		enc(w, api.ApplyResponse{Results: []api.OpResult{{Op: op.Op, Path: op.Path, SHA256: sum(f.notes[op.Path])}}})
	})
	return mux
}

func writeToken(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(p, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadLoadCoversMixAgainstFake(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newClient(srv.URL, "secret", 4)
	cp, err := loadCorpus(context.Background(), c, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.paths) != 3 {
		t.Fatalf("paths = %v", cp.paths)
	}
	hasWord := func(w string) bool {
		for _, x := range cp.words {
			if x == w {
				return true
			}
		}
		return false
	}
	if !hasWord("gardening") || !hasWord("旅行") {
		t.Errorf("title words = %v", cp.words)
	}
	mix, _ := parseMix(defaultMix)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	pr := runReadLoad(ctx, c, cp, mix, 4, 1)
	if len(pr.Ops) != len(readOps) {
		t.Errorf("rows = %d, want all %d operations exercised", len(pr.Ops), len(readOps))
	}
	for _, o := range pr.Ops {
		if o.Errors != 0 {
			t.Errorf("%s: %d errors: %v", o.Name, o.Errors, pr.ErrorSamples)
		}
	}
	if pr.OverallQPS <= 0 {
		t.Error("overall qps not computed")
	}
}

func TestLoadCorpusUsesQueriesFile(t *testing.T) {
	srv := httptest.NewServer(newFake().handler())
	defer srv.Close()
	qf := filepath.Join(t.TempDir(), "q.txt")
	if err := os.WriteFile(qf, []byte("alpha beta\n\n  gamma \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cp, err := loadCorpus(context.Background(), newClient(srv.URL, "secret", 1), qf)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cp.queries, "|") != "alpha beta|gamma" {
		t.Errorf("queries = %q", cp.queries)
	}
}

func newWorker(c *api.Client, rec *recorder) *writeWorker {
	return &writeWorker{id: 7, c: c, rec: rec, rng: rand.New(rand.NewSource(1)), lines: map[string]string{}}
}

func TestEditAppendsFirstThenEditsOwnLine(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	rec := newRecorder()
	w := newWorker(newClient(srv.URL, "secret", 2), rec)
	ctx := context.Background()
	const p = "codex-mem/cooking.md"

	w.doEdit(ctx, p) // nothing of ours yet: appends, then edits that line

	ops := f.appliedOps()
	if len(ops) != 2 || ops[0].Op != api.OpAppend || ops[1].Op != api.OpEdit {
		t.Fatalf("ops = %+v", ops)
	}
	if ops[1].SHA256 == nil || *ops[1].SHA256 == "" {
		t.Error("edit must carry the sha it read")
	}
	if n := f.note(p); !strings.Contains(n, " edited") || strings.Count(n, "bench 7") != 1 {
		t.Errorf("note = %q", n)
	}
	pr := rec.summarize(writeOps, time.Second)
	got := map[string]OpReport{}
	for _, o := range pr.Ops {
		got[o.Name] = o
	}
	if got["append"].Count != 1 || got["edit"].Count != 1 || got["visibility"].Count != 2 {
		t.Errorf("counts = %+v", got)
	}
	if got["edit"].Errors != 0 || got["edit"].Conflicts != 0 {
		t.Errorf("unexpected failures: %+v", got["edit"])
	}
}

func TestEditConflictIsRetriedOnceAfterRereading(t *testing.T) {
	tests := []struct {
		name          string
		conflicts     int
		wantConflicts int
		wantOK        int
		wantEditCalls int
	}{
		{"one conflict then success", 1, 1, 1, 2},
		{"two conflicts give up", 2, 2, 0, 2},
		{"no conflict", 0, 0, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			srv := httptest.NewServer(f.handler())
			defer srv.Close()
			rec := newRecorder()
			w := newWorker(newClient(srv.URL, "secret", 2), rec)
			ctx := context.Background()
			const p = "codex-mem/cooking.md"
			w.doAppend(ctx, p)
			f.mu.Lock()
			f.conflicts = tt.conflicts
			f.applies = nil
			f.mu.Unlock()

			w.doEdit(ctx, p)

			edits := 0
			for _, op := range f.appliedOps() {
				if op.Op == api.OpEdit {
					edits++
				}
			}
			if edits != tt.wantEditCalls {
				t.Errorf("edit calls = %d, want %d", edits, tt.wantEditCalls)
			}
			var row OpReport
			for _, o := range rec.summarize(writeOps, time.Second).Ops {
				if o.Name == "edit" {
					row = o
				}
			}
			if row.Conflicts != tt.wantConflicts || row.Count-row.Conflicts-row.Errors != tt.wantOK || row.Errors != 0 {
				t.Errorf("edit row = %+v", row)
			}
		})
	}
}

func TestVisibilityTimesOutWhenWriteNeverAppears(t *testing.T) {
	f := newFake()
	f.hide = true
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	rec := newRecorder()
	w := newWorker(newClient(srv.URL, "secret", 2), rec)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	w.checkVisible(ctx, "codex-mem/cooking.md", "never", "marker")
	// The phase context ended first, so nothing is recorded as a failure.
	if pr := rec.summarize(writeOps, time.Second); len(pr.Ops) != 0 {
		t.Errorf("ops = %+v, want none", pr.Ops)
	}
}

func TestWriteLoadConcurrentWorkersStayConsistent(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newClient(srv.URL, "secret", 8)
	paths, err := listWritable(context.Background(), c, "codex-mem")
	if err != nil || len(paths) != 2 {
		t.Fatalf("paths %v err %v", paths, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	pr := runWriteLoad(ctx, c, paths, 4, 3)
	rows := map[string]OpReport{}
	for _, o := range pr.Ops {
		rows[o.Name] = o
	}
	if rows["append"].Count == 0 || rows["visibility"].Count == 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows["visibility"].Errors != 0 || rows["append"].Errors != 0 || rows["edit"].Errors != 0 {
		t.Errorf("errors: %+v samples %v", rows, pr.ErrorSamples)
	}
	if pr.Concurrency != 4 {
		t.Errorf("concurrency = %d", pr.Concurrency)
	}
}

func TestListWritableErrors(t *testing.T) {
	srv := httptest.NewServer(newFake().handler())
	defer srv.Close()
	if _, err := listWritable(context.Background(), newClient(srv.URL, "secret", 1), "missing-space"); err == nil {
		t.Error("expected an error for a space without notes")
	}
}

func TestReportFormattingAndJSON(t *testing.T) {
	rep := Report{Read: &PhaseReport{Concurrency: 8, DurationS: 30, OverallQPS: 123.4, Ops: []OpReport{
		{Name: "search", Count: 100, Errors: 1, Conflicts: 0, QPS: 3.3, P50: 1.5, P90: 2.5, P99: 9.99, Max: 12},
	}, ErrorSamples: []string{"search: bad\nthing"}}}
	var buf bytes.Buffer
	rep.Print(&buf)
	out := buf.String()
	for _, want := range []string{"read load (concurrency 8, 30.0s)", "operation", "p99 ms", "search", "9.99", "overall qps: 123.4", "error sample: search: bad thing"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "write load") {
		t.Error("write table printed without write results")
	}

	path := filepath.Join(t.TempDir(), "out.json")
	if err := writeJSON(path, rep); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var back Report
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Read == nil || back.Write != nil || back.Read.Ops[0].P99 != 9.99 || back.Read.Concurrency != 8 {
		t.Errorf("round trip = %+v", back)
	}
	if !strings.Contains(string(raw), `"p99_ms"`) {
		t.Errorf("json keys: %s", raw)
	}
}

func TestRunEndToEndAgainstFakes(t *testing.T) {
	readSrv := httptest.NewServer(newFake().handler())
	defer readSrv.Close()
	f := newFake()
	writeSrv := httptest.NewServer(f.handler())
	defer writeSrv.Close()
	tok := writeToken(t)
	jsonPath := filepath.Join(t.TempDir(), "r.json")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"--url", readSrv.URL, "--token-file", tok, "--duration", "200ms", "--concurrency", "2",
		"--write-url", writeSrv.URL, "--write-duration", "200ms", "--write-concurrency", "2",
		"--json", jsonPath,
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("code %d stderr %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "read load") || !strings.Contains(out.String(), "write load") {
		t.Errorf("stdout:\n%s", out.String())
	}
	if !f.sawAuth.Load() && len(f.appliedOps()) == 0 {
		t.Error("write instance saw no traffic")
	}
	if _, err := os.Stat(jsonPath); err != nil {
		t.Errorf("json not written: %v", err)
	}
}

func TestRunInterruptedStillReports(t *testing.T) {
	srv := httptest.NewServer(newFake().handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	var out, errb bytes.Buffer
	code := run(ctx, []string{"--url", srv.URL, "--token-file", writeToken(t), "--duration", "1h", "--concurrency", "2"}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "read load") || !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("code %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestRunOperationalFailures(t *testing.T) {
	srv := httptest.NewServer(newFake().handler())
	defer srv.Close()
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"missing token file", []string{"--url", srv.URL, "--token-file", "/nonexistent/tok"}, 1},
		{"unreachable server", []string{"--url", "http://127.0.0.1:1", "--token-file", writeToken(t), "--duration", "1s"}, 1},
		{"missing url", []string{"--token-file", writeToken(t)}, 2},
		{"bad mix", []string{"--url", srv.URL, "--token-file", writeToken(t), "--mix", "nope=1"}, 2},
		{"bad flag", []string{"--bogus"}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := run(context.Background(), tt.args, &out, &errb); code != tt.want {
				t.Errorf("code %d want %d (stderr %s)", code, tt.want, errb.String())
			}
		})
	}
}

func TestRunWriteOnlyWhenReadDurationIsZero(t *testing.T) {
	srv := httptest.NewServer(newFake().handler())
	defer srv.Close()
	w := httptest.NewServer(newFake().handler())
	defer w.Close()
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"--url", srv.URL, "--token-file", writeToken(t), "--duration", "0",
		"--write-url", w.URL, "--write-duration", "150ms", "--write-concurrency", "1"}, &out, &errb)
	if code != 0 || strings.Contains(out.String(), "read load") || !strings.Contains(out.String(), "write load") {
		t.Errorf("code %d out %q err %q", code, out.String(), errb.String())
	}
	if code := run(context.Background(), []string{"--url", srv.URL, "--token-file", writeToken(t), "--duration", "0"}, &out, &errb); code != 2 {
		t.Errorf("duration 0 without write-url: code %d, want 2", code)
	}
}
