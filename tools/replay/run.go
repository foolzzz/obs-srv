package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Options configure a replay.
type Options struct {
	Vault      string
	SrvBin     string
	CLIBin     string
	ConfigFile string
	TokenFile  string
	SkillFile  string
	ClaudeBin  string
	Model      string
	MaxTurns   int
	Timeout    time.Duration
	DenyPaths  []string // paths the agent must never touch (private vaults)
}

// RunResult is one (task, mode) outcome; it is one line of runs.jsonl.
type RunResult struct {
	Task         string   `json:"task"`
	Mode         string   `json:"mode"`
	Pass         bool     `json:"pass"`
	FailedChecks []string `json:"failed_checks,omitempty"`
	// PurityViolations lists Bash commands that broke the mode's rules (see purity.go).
	PurityViolations []string `json:"purity_violations"`
	NewCommits       int      `json:"new_commits"`
	WallMS           int64    `json:"duration_ms"`
	Error            string   `json:"error,omitempty"`
	*Metrics
}

// vaultMarker is part of every vault copy's path; obs mode denies shell commands containing it.
const vaultMarker = "obsreplay-vault"

const (
	modeObs   = "obs"
	modeFiles = "files"
)

const obsPrompt = "The knowledge vault is only reachable through obs-cli."
const filesPrompt = "The knowledge vault is the current directory (Markdown notes, git repository). Commit changes with git: one commit per task, message = a one-line reason."

// runLayout places the vault copy where a data directory keeps its vault
// "default" (<data>/vaults/default), so a server started on dataDir serves the
// copy without any vault path in the seed.
func runLayout(tmp string) (dataDir, copyDir string) {
	dataDir = filepath.Join(tmp, "data")
	return dataDir, filepath.Join(dataDir, "vaults", "default")
}

// RunOne executes one task in one mode on a fresh copy of the vault.
func RunOne(ctx context.Context, o Options, t Task, mode string) (res RunResult) {
	res = RunResult{Task: t.ID, Mode: mode, PurityViolations: []string{}, Metrics: &Metrics{ToolsByName: map[string]int{}}}
	start := time.Now()
	defer func() { res.WallMS = time.Since(start).Milliseconds() }()
	fail := func(err error) RunResult { res.Error = err.Error(); return res }

	// The copy lives under a distinctively named root so that obs mode can
	// deny any shell command mentioning it (vaultMarker).
	tmp, err := os.MkdirTemp("", vaultMarker+"-*")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(tmp)
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		return fail(err)
	}
	dataDir, copyDir := runLayout(tmp)
	if err := copyVault(ctx, o.Vault, copyDir); err != nil {
		return fail(err)
	}
	baseHead, err := gitOut(ctx, copyDir, "rev-parse", "HEAD")
	if err != nil {
		return fail(fmt.Errorf("pristine vault is not a git repository with a commit: %w", err))
	}

	agentDir := copyDir
	var extraEnv []string
	var stopSrv func()
	if mode == modeObs {
		if agentDir, err = os.MkdirTemp("", "replay-agent-*"); err != nil {
			return fail(err)
		}
		defer os.RemoveAll(agentDir)
		tok, err := os.ReadFile(o.TokenFile)
		if err != nil {
			return fail(err)
		}
		url, stop, err := startSrv(ctx, o, dataDir, tmp)
		if err != nil {
			return fail(err)
		}
		stopSrv = stop
		defer stopSrv()
		extraEnv = []string{"OBS_URL=" + url, "OBS_TOKEN=" + strings.TrimSpace(string(tok)),
			"PATH=" + filepath.Dir(o.CLIBin) + string(os.PathListSeparator) + os.Getenv("PATH")}
	}

	sys, err := systemPrompt(o, mode)
	if err != nil {
		return fail(err)
	}
	args := claudeArgs(o, mode, sys)
	m, runErr := runClaude(ctx, o, agentDir, args, t.Prompt, extraEnv)
	res.Metrics = m
	if runErr != nil {
		res.Error = runErr.Error()
	}
	if mode == modeObs {
		stopSrv() // flush before inspecting the copy; idempotent
	}
	n, err := gitOut(ctx, copyDir, "rev-list", "--count", baseHead+"..HEAD")
	if err == nil {
		res.NewCommits, _ = strconv.Atoi(n)
	}
	res.FailedChecks = evalChecks(t.Checks, m.Answer, copyDir, res.NewCommits)
	res.PurityViolations = append(res.PurityViolations, PurityViolations(mode, m.BashCommands)...)
	if len(res.PurityViolations) > 0 {
		res.FailedChecks = append(res.FailedChecks, fmt.Sprintf("purity: %d command(s) outside the mode's rules, first: %s", len(res.PurityViolations), res.PurityViolations[0]))
	}
	res.Pass = res.Error == "" && len(res.FailedChecks) == 0
	return res
}

func systemPrompt(o Options, mode string) (string, error) {
	if mode == modeFiles {
		return filesPrompt, nil
	}
	skill, err := os.ReadFile(o.SkillFile)
	if err != nil {
		return "", err
	}
	return string(skill) + "\n\n" + obsPrompt, nil
}

// claudeArgs builds the isolated headless invocation: no setting sources,
// permissions bypassed (so no command shape is refused), isolation by deny rules.
func claudeArgs(o Options, mode, sys string) []string {
	args := []string{"-p", "--model", o.Model, "--output-format", "stream-json", "--verbose",
		"--max-turns", strconv.Itoa(o.MaxTurns), "--append-system-prompt", sys,
		"--setting-sources", "", "--permission-mode", "bypassPermissions"}
	// bypassPermissions lets compound shell commands (heredocs, &&, pipes) run;
	// deny rules still apply in that mode, --tools limits the available tools
	// and the purity audit flags shell commands outside the mode's rules.
	var tools string
	var deny []string
	if mode == modeObs {
		tools = "Bash"
		deny = []string{"Read", "Grep", "Glob", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch", "Task",
			"Bash(*" + vaultMarker + "*)"}
	} else {
		tools = "Read,Grep,Glob,Edit,Write,Bash"
		deny = []string{"Bash(obs-cli:*)", "WebFetch", "WebSearch", "Task", "NotebookEdit"}
	}
	args = append(args, "--tools", tools)
	// The pristine vault is off limits too: runs work on their copy only.
	hidden := append([]string{o.Vault}, o.DenyPaths...)
	if r, err := filepath.EvalSymlinks(o.Vault); err == nil {
		hidden = append(hidden, r)
	}
	for _, p := range hidden {
		abs := "/" + filepath.ToSlash(p) + "/**"
		for _, tool := range []string{"Read", "Grep", "Glob", "Edit", "Write"} {
			deny = append(deny, tool+"("+abs+")")
		}
		deny = append(deny, "Bash(*"+filepath.ToSlash(p)+"*)")
	}
	args = append(args, "--disallowedTools")
	args = append(args, deny...)
	return args
}

func runClaude(ctx context.Context, o Options, dir string, args []string, prompt string, extraEnv []string) (*Metrics, error) {
	cctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, o.ClaudeBin, args...)
	cmd.Dir = dir
	cmd.Env = childEnv(extraEnv)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var stderr tailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return &Metrics{ToolsByName: map[string]int{}}, err
	}
	if err := cmd.Start(); err != nil {
		return &Metrics{ToolsByName: map[string]int{}}, err
	}
	m, perr := ParseStream(out)
	if perr != nil {
		io.Copy(io.Discard, out)
	}
	werr := cmd.Wait()
	switch {
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		return m, fmt.Errorf("timeout after %s", o.Timeout)
	case ctx.Err() != nil:
		return m, ctx.Err()
	case werr != nil && !m.SawResult:
		return m, fmt.Errorf("claude: %v: %s", werr, stderr.String())
	case !m.SawResult:
		return m, errors.New("no result event in agent output")
	case m.IsError:
		return m, fmt.Errorf("agent ended with %s", m.Subtype)
	}
	return m, nil
}

// childEnv drops variables that would tie the child to this interactive
// session or to a previous vault connection, then applies extra.
func childEnv(extra []string) []string {
	drop := []string{"OBS_", "CMUX_", "CLAUDECODE", "CLAUDE_CODE_MESSAGING", "CLAUDE_CODE_SESSION", "CLAUDE_CODE_CHILD", "CLAUDE_PID"}
	var env []string
outer:
	for _, kv := range os.Environ() {
		for _, p := range drop {
			if strings.HasPrefix(kv, p) {
				continue outer
			}
		}
		env = append(env, kv)
	}
	env = append(env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	// later entries win for duplicate keys in exec
	return append(env, extra...)
}

func copyVault(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "rsync", "-a", "--delete", strings.TrimRight(src, "/")+"/", dst+"/").CombinedOutput()
	if err != nil {
		return fmt.Errorf("rsync: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// startSrv launches obs-srv on a fresh data directory (whose vaults/default is
// the vault copy) on a free loopback port and waits for /readyz. The first
// start creates the catalog in dataDir and imports o.ConfigFile as the seed.
func startSrv(ctx context.Context, o Options, dataDir, tmp string) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	addr := ln.Addr().String()
	ln.Close()
	cmd := exec.Command(o.SrvBin, "serve")
	// childEnv drops ambient OBS_* settings that would redirect the server.
	cmd.Env = childEnv([]string{"OBS_DATA_DIR=" + dataDir, "OBS_LISTEN=" + addr, "OBS_SEED=" + o.ConfigFile})
	logf, err := os.Create(filepath.Join(tmp, "srv.log"))
	if err != nil {
		return "", nil, err
	}
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return "", nil, err
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		logf.Close()
	}
	url := "http://" + addr
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return "", nil, errors.New("obs-srv exited during startup")
		case <-ctx.Done():
			stop()
			return "", nil, ctx.Err()
		default:
		}
		if resp, err := http.Get(url + "/readyz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return url, stop, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	return "", nil, errors.New("obs-srv not ready within 30s")
}

// tailBuffer keeps the last 2 KiB written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}
func (t *tailBuffer) String() string { return strings.TrimSpace(string(t.b)) }

// CheckVault refuses vaults that are, contain or sit inside a protected path.
func CheckVault(vault string, deny []string) error {
	v, err := filepath.EvalSymlinks(vault)
	if err != nil {
		return fmt.Errorf("vault: %w", err)
	}
	if v, err = filepath.Abs(v); err != nil {
		return err
	}
	for _, d := range deny {
		dr := d
		if r, err := filepath.EvalSymlinks(d); err == nil {
			dr = r
		}
		if within(v, dr) || within(dr, v) {
			return fmt.Errorf("refusing to run: --vault %s overlaps protected path %s", vault, d)
		}
	}
	return nil
}

func within(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
