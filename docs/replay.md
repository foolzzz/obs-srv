# Workflow replay

`tools/replay` measures whether an AI agent does vault work at least as well, and as cheaply, with `obs-cli` (mode `obs`) as with direct file access (mode `files`). The harness is generic; the task set is private and lives outside the repository. It drives the `claude` CLI headless, once per (task, mode), on a fresh copy of a pristine vault.

## Run

```sh
go run ./tools/replay \
  --tasks /path/to/tasks.yaml \
  --vault /path/to/pristine-vault \
  --obs-srv-bin ./obs-srv --obs-cli-bin ./obs-cli \
  --config /path/to/obs-srv-config.yaml --token-file /path/to/caller-token \
  --skill skills/obs-cli/SKILL.md \
  --model haiku --modes obs,files --out local/replay/run1
```

`tools/replay/smoke.sh [model]` builds the binaries, turns `testdata/vault` into a temporary git repository, and runs `tools/replay/testdata/tasks.example.yaml` in both modes.

| Flag | Meaning |
|---|---|
| `--tasks` | tasks YAML (required) |
| `--vault` | pristine vault, a git repository with at least one commit; never modified (required) |
| `--obs-srv-bin`, `--obs-cli-bin`, `--config`, `--token-file`, `--skill` | needed for mode `obs`; `--config` is a seed in the old config format (see `deploy/config.example.yaml`) that lists the caller whose token is in `--token-file`; it must not set `dir:` on the vault `default`, because the harness places the copy at that vault's default location |
| `--model` | default `sonnet` |
| `--modes` | `obs,files` (default) |
| `--only` | comma-separated task ids |
| `--max-turns` | per run, default 30 |
| `--timeout` | per run, default 10m |
| `--parallel` | runs in parallel, default 1 |
| `--deny-path` | extra path the agent must never touch (repeatable) |
| `--claude-bin` | claude binary, default `claude` |
| `--out` | default `local/replay/<timestamp>/` |

## Tasks file

```yaml
- id: some-id
  kind: read            # or write
  prompt: "..."
  checks:
    answer_contains: ["x"]                  # case-insensitive
    answer_contains_any: [["a", "b"], ["c"]]  # each group: at least one alternative
    answer_not_contains: ["y"]
    files:                                  # evaluated on the vault copy after the run
      - {path: notes/a.md, contains: ["z"], not_contains: ["w"], exists: true}
    min_new_commits: 1                      # commits after the pristine HEAD
```

A file check with `contains` requires the file to exist unless `exists: false` is given. An example is in `tools/replay/testdata/tasks.example.yaml`.

## One run

1. `rsync -a --delete` the pristine vault into a temp dir.
2. The copy lives under a temp dir named `obsreplay-vault-*`, at `data/vaults/default`, the place where a data directory keeps its vault `default`. Mode `obs`: start obs-srv on a free 127.0.0.1 port with `OBS_DATA_DIR` set to that run's own `data/` directory (a fresh catalog every run) and `--config` as `OBS_SEED`, and wait for `/readyz`; the seed is imported on that first start and the server serves the copy as vault `default`. The agent runs in an empty temp dir with `OBS_URL`, `OBS_TOKEN` and `PATH` containing obs-cli, and gets the skill text plus "The knowledge vault is only reachable through obs-cli." appended to its system prompt. Only the Bash tool is available (`--tools Bash`), and the agent is audited to use only obs-cli (see Purity audit).
   Mode `files`: the agent runs in the copy with Read, Grep, Glob, Edit, Write and Bash (`--tools`); obs-cli and the web tools are denied.
3. Parse the `stream-json` output: tool calls by name, bytes of tool results, assistant turns, final answer, cost, duration, token usage.
4. Stop obs-srv, count commits since the pristine HEAD, evaluate the checks, delete the temp dirs.

## Isolation

The user's own Claude Code settings, CLAUDE.md and memory must not leak into a run, and an agent must not reach a private vault. Layers, outermost first:

- **The vault is refused up front.** `$HOME/obs` plus every `--deny-path` (also in symlink-resolved form) are protected; a `--vault` that equals, contains or lies inside one makes the harness exit before starting anything.
- **`--setting-sources ""`** loads no user, project or local settings (and with them no global CLAUDE.md); authentication still works. Auto-memory is switched off with `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`, and variables that tie the child to the parent session (`CLAUDECODE`, `CLAUDE_CODE_SESSION*`, `CMUX_*`, `OBS_*` ...) are removed from its environment.
- **`--permission-mode bypassPermissions`** so that no command shape (heredoc, `&&`, pipes, quoted `#`) is refused and agents never stall on a permission question. Deny rules still apply in this mode (verified for Read, Grep and Bash, including `cd <dir> && cat <file>`). `--tools` limits the available tools: Bash only in obs mode, file tools plus Bash in files mode.
- **Deny rules** for each protected path and for the pristine `--vault` on Read, Grep, Glob, Edit, Write and `Bash(*<path>*)`. In obs mode additionally Read, Grep, Glob, Edit, Write, NotebookEdit, WebFetch, WebSearch and Task, and any Bash command containing `obsreplay-vault` (the vault copy). In files mode `Bash(obs-cli:*)` and the web tools.

Residual risk: bypass mode does not scope file tools to the copy, so paths other than the protected ones (for example `/etc`) are readable, and a protected path built at run time (`cat $(echo /pri)vate/x`) is not blocked by name. In obs mode a Bash command that does not spell the vault copy's path can still reach it; the purity audit exists to catch that. The harness is not a sandbox; run it as a user whose private data is not otherwise exposed. (The Claude Code OS sandbox was tried and hung in headless runs.)

## Purity audit

Every Bash command in the stream is parsed (quotes, heredocs, redirections, pipes, `&&`, `||`, `;`, newlines, parentheses, `$(...)` and backticks). In obs mode a command is a violation if any simple command in it runs a program other than `obs-cli`, plumbing that only produces text (`echo`, `printf`, `true`, `export`, `cat` without file operands), or a filter (`head`, `grep`, `jq`, ...) that reads a pipe. In files mode any use of `obs-cli` is a violation. Violations are listed in `purity_violations` in `runs.jsonl`, shown in the report, and make the run FAIL with a `purity:` reason. The auditor is a heuristic parser, not a shell: it errs towards flagging.

## Output

`--out` gets `runs.jsonl` (one object per run: task, mode, pass, failed_checks, tool_calls, tool_calls_by_tool, result_bytes, turns, tokens, cost_usd, durations, error, final answer) and `report.md` (per task both modes side by side, failures, and a per-mode summary with pass rate, median and total tool calls, result bytes, tokens, cost, duration). Transcripts are not stored. Keep the output under `local/`, which git ignores.
