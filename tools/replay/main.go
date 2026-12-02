// Command replay measures whether an AI agent does vault work as well and as
// cheaply with obs-cli ("obs" mode) as with direct file access ("files" mode).
// See docs/replay.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	var (
		tasksFile = fs.String("tasks", "", "tasks YAML file (required)")
		o         Options
		modes     = fs.String("modes", "obs,files", "comma-separated modes: obs, files")
		only      = fs.String("only", "", "comma-separated task ids to run")
		out       = fs.String("out", "", "output directory (default local/replay/<timestamp>)")
		parallel  = fs.Int("parallel", 1, "runs in parallel")
		deny      listFlag
	)
	fs.StringVar(&o.Vault, "vault", "", "pristine vault directory, a git repository (required)")
	fs.StringVar(&o.SrvBin, "obs-srv-bin", "", "obs-srv binary (obs mode)")
	fs.StringVar(&o.CLIBin, "obs-cli-bin", "", "obs-cli binary (obs mode)")
	fs.StringVar(&o.ConfigFile, "config", "", "obs-srv seed (old config format) listing the caller of --token-file (obs mode)")
	fs.StringVar(&o.TokenFile, "token-file", "", "file holding one caller's token (obs mode)")
	fs.StringVar(&o.SkillFile, "skill", "", "skills/obs-cli/SKILL.md (obs mode)")
	fs.StringVar(&o.ClaudeBin, "claude-bin", "claude", "claude CLI binary")
	fs.StringVar(&o.Model, "model", "sonnet", "model alias or id")
	fs.IntVar(&o.MaxTurns, "max-turns", 30, "max agent turns per run")
	fs.DurationVar(&o.Timeout, "timeout", 10*time.Minute, "timeout per run")
	fs.Var(&deny, "deny-path", "extra path the agent must never touch and the vault must not overlap (repeatable); $HOME/obs is always protected")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tasksFile == "" || o.Vault == "" {
		return fmt.Errorf("--tasks and --vault are required")
	}
	ms, err := parseModes(*modes)
	if err != nil {
		return err
	}
	if o.DenyPaths, err = protectedPaths(deny); err != nil {
		return err
	}
	if err := CheckVault(o.Vault, o.DenyPaths); err != nil {
		return err
	}
	if o.Vault, err = filepath.Abs(o.Vault); err != nil {
		return err
	}
	for _, m := range ms {
		if m == modeObs {
			for name, v := range map[string]string{"--obs-srv-bin": o.SrvBin, "--obs-cli-bin": o.CLIBin, "--config": o.ConfigFile, "--token-file": o.TokenFile, "--skill": o.SkillFile} {
				if v == "" {
					return fmt.Errorf("%s is required for mode obs", name)
				}
			}
			for _, p := range []*string{&o.SrvBin, &o.CLIBin, &o.ConfigFile, &o.TokenFile, &o.SkillFile} {
				if *p, err = filepath.Abs(*p); err != nil {
					return err
				}
			}
		}
	}
	tasks, err := LoadTasks(*tasksFile)
	if err != nil {
		return err
	}
	var ids []string
	if *only != "" {
		ids = strings.Split(*only, ",")
	}
	if tasks, err = filterTasks(tasks, ids); err != nil {
		return err
	}
	if *out == "" {
		*out = filepath.Join("local", "replay", time.Now().Format("20060102-150405"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	results := runAll(ctx, o, tasks, ms, *parallel)
	if err := WriteOutputs(*out, tasks, ms, results); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "results written to", *out)
	return nil
}

func parseModes(s string) ([]string, error) {
	var ms []string
	for _, m := range strings.Split(s, ",") {
		m = strings.TrimSpace(m)
		if m != modeObs && m != modeFiles {
			return nil, fmt.Errorf("unknown mode %q (want obs or files)", m)
		}
		ms = append(ms, m)
	}
	return ms, nil
}

// protectedPaths returns $HOME/obs plus the extras, each in raw and symlink-resolved form.
func protectedPaths(extra []string) ([]string, error) {
	var base []string
	if home, err := os.UserHomeDir(); err == nil {
		base = append(base, filepath.Join(home, "obs"))
	}
	base = append(base, extra...)
	seen := map[string]bool{}
	var out []string
	for _, p := range base {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		cands := []string{abs}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			cands = append(cands, r)
		}
		for _, c := range cands {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func runAll(ctx context.Context, o Options, tasks []Task, modes []string, parallel int) []RunResult {
	type job struct {
		i    int
		task Task
		mode string
	}
	var jobs []job
	for _, t := range tasks {
		for _, m := range modes {
			jobs = append(jobs, job{len(jobs), t, m})
		}
	}
	results := make([]RunResult, len(jobs))
	ch := make(chan job)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for w := 0; w < max(parallel, 1); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				r := RunOne(ctx, o, j.task, j.mode)
				results[j.i] = r
				mu.Lock()
				fmt.Fprintf(os.Stderr, "%-24s %-5s pass=%v calls=%d err=%s\n", j.task.ID, j.mode, r.Pass, r.ToolCalls, r.Error)
				mu.Unlock()
			}
		}()
	}
	for _, j := range jobs {
		ch <- j
	}
	close(ch)
	wg.Wait()
	return results
}
