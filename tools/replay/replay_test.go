package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseTasks(t *testing.T) {
	cases := []struct {
		name, yaml, wantErr string
	}{
		{"valid", "- {id: a, kind: read, prompt: p}\n- {id: b, kind: write, prompt: q, checks: {min_new_commits: 1}}", ""},
		{"example file", "", ""},
		{"missing id", "- {kind: read, prompt: p}", "missing id"},
		{"bad kind", "- {id: a, kind: poke, prompt: p}", "kind must be"},
		{"missing prompt", "- {id: a, kind: read}", "missing prompt"},
		{"duplicate id", "- {id: a, kind: read, prompt: p}\n- {id: a, kind: read, prompt: p}", "duplicate"},
		{"unknown field", "- {id: a, kind: read, prompt: p, chekcs: {}}", "parse tasks"},
		{"file check without path", "- {id: a, kind: read, prompt: p, checks: {files: [{contains: [x]}]}}", "without path"},
		{"negative commits", "- {id: a, kind: write, prompt: p, checks: {min_new_commits: -1}}", "min_new_commits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := []byte(c.yaml)
			if c.name == "example file" {
				var err error
				if raw, err = os.ReadFile("testdata/tasks.example.yaml"); err != nil {
					t.Fatal(err)
				}
			}
			tasks, err := ParseTasks(raw)
			if c.wantErr == "" {
				if err != nil || len(tasks) == 0 {
					t.Fatalf("got %v, %v", tasks, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, c.wantErr)
			}
		})
	}
}

func TestFilterTasks(t *testing.T) {
	ts := []Task{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	got, err := filterTasks(ts, []string{"c", "a"})
	if err != nil || len(got) != 2 || got[0].ID != "c" {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := filterTasks(ts, []string{"zzz"}); err == nil {
		t.Fatal("unknown id accepted")
	}
	if got, _ := filterTasks(ts, nil); len(got) != 3 {
		t.Fatal("empty filter must keep all")
	}
}

func TestEvalChecks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "n.md"), []byte("Water the ferns on Tuesday"), 0o644); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	cases := []struct {
		name    string
		c       Checks
		answer  string
		commits int
		want    int // number of failed checks
	}{
		{"empty checks pass", Checks{}, "x", 0, 0},
		{"contains is case-insensitive", Checks{AnswerContains: []string{"FERN"}}, "ferns", 0, 0},
		{"contains missing", Checks{AnswerContains: []string{"basil"}}, "ferns", 0, 1},
		{"any: one alternative suffices", Checks{AnswerContainsAny: [][]string{{"a", "ferns"}}}, "ferns", 0, 0},
		{"any: none match", Checks{AnswerContainsAny: [][]string{{"a", "b"}}}, "ferns", 0, 1},
		{"not contains hit", Checks{AnswerNotContains: []string{"fern"}}, "Ferns", 0, 1},
		{"file contains", Checks{Files: []FileCheck{{Path: "n.md", Contains: []string{"Tuesday"}}}}, "", 0, 0},
		{"file missing text", Checks{Files: []FileCheck{{Path: "n.md", Contains: []string{"Friday"}}}}, "", 0, 1},
		{"file not_contains hit", Checks{Files: []FileCheck{{Path: "n.md", NotContains: []string{"ferns"}}}}, "", 0, 1},
		{"file must exist by default with contains", Checks{Files: []FileCheck{{Path: "gone.md", Contains: []string{"x"}}}}, "", 0, 1},
		{"exists true", Checks{Files: []FileCheck{{Path: "n.md", Exists: &yes}}}, "", 0, 0},
		{"exists false but present", Checks{Files: []FileCheck{{Path: "n.md", Exists: &no}}}, "", 0, 1},
		{"exists false and absent", Checks{Files: []FileCheck{{Path: "gone.md", Exists: &no}}}, "", 0, 0},
		{"path escape rejected", Checks{Files: []FileCheck{{Path: "../x", Exists: &no}}}, "", 0, 1},
		{"commits enough", Checks{MinNewCommits: 1}, "", 2, 0},
		{"commits too few", Checks{MinNewCommits: 2}, "", 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := evalChecks(c.c, c.answer, dir, c.commits); len(got) != c.want {
				t.Fatalf("failed = %v, want %d", got, c.want)
			}
		})
	}
}

func TestParseStreamFixture(t *testing.T) {
	f, err := os.Open("testdata/stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := ParseStream(f)
	if err != nil {
		t.Fatal(err)
	}
	if m.ToolCalls != 3 || m.ToolsByName["Bash"] != 2 || m.ToolsByName["Read"] != 1 {
		t.Errorf("tool calls = %d %v", m.ToolCalls, m.ToolsByName)
	}
	if m.ResultBytes != 5+10+3 {
		t.Errorf("result bytes = %d, want 18", m.ResultBytes)
	}
	if m.Answer != "The answer is 42." || !m.SawResult || m.IsError {
		t.Errorf("answer/result = %q %v %v", m.Answer, m.SawResult, m.IsError)
	}
	if m.Turns != 3 || m.CostUSD != 0.0123 || m.DurationMS != 4567 {
		t.Errorf("turns/cost/duration = %d %v %d", m.Turns, m.CostUSD, m.DurationMS)
	}
	if m.Tokens != (Tokens{Input: 10, Output: 20, CacheRead: 300, CacheCreation: 40}) {
		t.Errorf("tokens = %+v", m.Tokens)
	}
}

func TestParseStreamWithoutResultKeepsLastText(t *testing.T) {
	in := `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"partial"}]}}` + "\n"
	m, err := ParseStream(strings.NewReader(in))
	if err != nil || m.SawResult || m.Answer != "partial" || m.Turns != 1 {
		t.Fatalf("got %+v %v", m, err)
	}
}

func TestCheckVaultRefusesProtectedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	private := filepath.Join(home, "obs")
	if err := os.MkdirAll(filepath.Join(private, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	link := filepath.Join(other, "alias")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	deny, err := protectedPaths(nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, vault string
		refuse      bool
	}{
		{"exact protected path", private, true},
		{"inside protected path", filepath.Join(private, "sub"), true},
		{"symlink to protected path", link, true},
		{"parent of protected path", home, true},
		{"unrelated vault", other, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckVault(c.vault, deny)
			if (err != nil) != c.refuse {
				t.Fatalf("err = %v, refuse = %v", err, c.refuse)
			}
		})
	}
	if err := run([]string{"--tasks", "testdata/tasks.example.yaml", "--vault", private, "--modes", "files"}); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("run on protected vault: %v", err)
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, a := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, a...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
}

func TestRunOneFilesModeLifecycle(t *testing.T) {
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, "a.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInit(t, vault)
	// The fake agent edits and commits inside its working directory.
	bin, argsFile := writeFakeClaude(t, `echo more >> a.md
git add a.md && git -c user.name=t -c user.email=t@example.com commit -q -m edit`)
	o := Options{Vault: vault, ClaudeBin: bin, Model: "haiku", MaxTurns: 5, Timeout: time.Minute, DenyPaths: []string{"/nonexistent/private"}}
	task := Task{ID: "w", Kind: "write", Prompt: "do it", Checks: Checks{
		AnswerContains: []string{"42"},
		Files:          []FileCheck{{Path: "a.md", Contains: []string{"more"}}},
		MinNewCommits:  1,
	}}
	res := RunOne(context.Background(), o, task, modeFiles)
	if !res.Pass || res.Error != "" || res.NewCommits != 1 || res.ToolCalls != 3 {
		t.Fatalf("result = %+v (metrics %+v)", res, res.Metrics)
	}
	// The pristine vault is untouched.
	if b, _ := os.ReadFile(filepath.Join(vault, "a.md")); string(b) != "hello" {
		t.Fatalf("pristine vault modified: %q", b)
	}
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"--setting-sources", "bypassPermissions", "Bash(obs-cli:*)", "--tools", "Bash(*/nonexistent/private*)", "Read(//nonexistent/private/**)", "Read(//" + strings.TrimPrefix(vault, "/") + "/**)"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("claude args lack %q:\n%s", want, args)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	cwd := lines[len(lines)-1]
	if _, err := os.Stat(cwd); err == nil {
		t.Errorf("temp copy %s still exists after the run", cwd)
	}
	if strings.HasPrefix(cwd, vault) {
		t.Errorf("agent ran in the pristine vault")
	}
}

func TestRunOneReportsFailedChecksAndAgentErrors(t *testing.T) {
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, "a.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInit(t, vault)
	bin, _ := writeFakeClaude(t, "")
	o := Options{Vault: vault, ClaudeBin: bin, Model: "haiku", MaxTurns: 5, Timeout: time.Minute}
	res := RunOne(context.Background(), o, Task{ID: "r", Kind: "read", Prompt: "p", Checks: Checks{AnswerContains: []string{"nope"}}}, modeFiles)
	if res.Pass || len(res.FailedChecks) != 1 {
		t.Fatalf("want one failed check, got %+v", res)
	}

	hang, _ := writeFakeClaude(t, "sleep 30")
	o.ClaudeBin, o.Timeout = hang, 300*time.Millisecond
	res = RunOne(context.Background(), o, Task{ID: "r", Kind: "read", Prompt: "p"}, modeFiles)
	if res.Pass || !strings.Contains(res.Error, "timeout") {
		t.Fatalf("want timeout error, got %+v", res)
	}

	o.Vault = t.TempDir() // not a git repository
	res = RunOne(context.Background(), o, Task{ID: "r", Kind: "read", Prompt: "p"}, modeFiles)
	if res.Pass || res.Error == "" {
		t.Fatalf("want error for non-git vault, got %+v", res)
	}
}

func TestReportAndOutputs(t *testing.T) {
	tasks := []Task{{ID: "t1", Kind: "read"}, {ID: "t2", Kind: "write"}}
	mk := func(task, mode string, pass bool, calls int) RunResult {
		return RunResult{Task: task, Mode: mode, Pass: pass, WallMS: 2000,
			Metrics: &Metrics{ToolCalls: calls, ResultBytes: 100, CostUSD: 0.5, Tokens: Tokens{Input: 1, Output: 2}}}
	}
	results := []RunResult{mk("t1", "obs", true, 2), mk("t1", "files", true, 4), mk("t2", "obs", false, 6), mk("t2", "files", true, 8)}
	results[2].FailedChecks = []string{"answer_contains: \"x\" missing"}
	dir := t.TempDir()
	if err := WriteOutputs(dir, tasks, []string{"obs", "files"}, results); err != nil {
		t.Fatal(err)
	}
	rep, _ := os.ReadFile(filepath.Join(dir, "report.md"))
	for _, want := range []string{"| t1 | read |", "1/2 (50%)", "2/2 (100%)", "| obs | 2 | 1/2 (50%) | 4.0 | 8 |", "t2 / obs"} {
		if !strings.Contains(string(rep), want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	jl, _ := os.ReadFile(filepath.Join(dir, "runs.jsonl"))
	if n := strings.Count(string(jl), "\n"); n != 4 {
		t.Errorf("runs.jsonl lines = %d, want 4", n)
	}
	if !strings.Contains(string(jl), `"tool_calls":2`) {
		t.Errorf("runs.jsonl lacks flattened metrics: %s", jl)
	}
}

func TestMedian(t *testing.T) {
	if median([]int{3, 1, 2}) != 2 || median([]int{1, 2, 3, 4}) != 2.5 {
		t.Fatal("median wrong")
	}
}

func TestClaudeArgsPerMode(t *testing.T) {
	o := Options{Vault: "/pristine/vault", Model: "haiku", MaxTurns: 3, DenyPaths: []string{"/priv"}}
	obs := strings.Join(claudeArgs(o, modeObs, "sys"), " ")
	files := strings.Join(claudeArgs(o, modeFiles, "sys"), " ")
	for _, want := range []string{"--tools Bash ", "Read Grep Glob Edit Write NotebookEdit WebFetch WebSearch Task", "Bash(*" + vaultMarker + "*)", "Bash(*/priv*)", "Bash(*/pristine/vault*)"} {
		if !strings.Contains(obs, want) {
			t.Errorf("obs args lack %q: %s", want, obs)
		}
	}
	for _, want := range []string{"--tools Read,Grep,Glob,Edit,Write,Bash", "Bash(obs-cli:*)", "WebFetch", "Read(//priv/**)"} {
		if !strings.Contains(files, want) {
			t.Errorf("files args lack %q: %s", want, files)
		}
	}
	if strings.Contains(files, vaultMarker) {
		t.Error("files mode must not deny the vault copy")
	}
}

func TestRunOneFlagsPurityViolations(t *testing.T) {
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, "a.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInit(t, vault)
	// Raw fixture: its Bash commands call obs-cli, which files mode forbids.
	fixture, _ := filepath.Abs("testdata/stream.jsonl")
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+fixture+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := Options{Vault: vault, ClaudeBin: bin, Model: "haiku", MaxTurns: 5, Timeout: time.Minute}
	res := RunOne(context.Background(), o, Task{ID: "p", Kind: "read", Prompt: "p"}, modeFiles)
	if res.Pass || len(res.PurityViolations) != 2 || !strings.Contains(strings.Join(res.FailedChecks, ";"), "purity") {
		t.Fatalf("want 2 purity violations and a failed run, got %+v", res)
	}
	rep := Report([]Task{{ID: "p", Kind: "read"}}, []string{modeFiles}, []RunResult{res})
	if !strings.Contains(rep, "purity x2") || !strings.Contains(rep, "purity violations") {
		t.Errorf("report lacks purity info:\n%s", rep)
	}
}
