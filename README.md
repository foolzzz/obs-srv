# obs-srv

obs-srv is a headless HTTP service for an Obsidian-compatible Markdown vault. It serves the vault over a JSON REST API and a streamable HTTP MCP endpoint, and ships the `obs-cli` client. Notes stay files in a git repository: the service indexes them, enforces zone write rules, and records API writes and settled out-of-band edits as commits.

This README takes you from a clean machine to an AI agent that reads and writes the vault. For what obs-srv does differently from Obsidian itself, see [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian).

## Prerequisites

| Tool | Needed for |
| --- | --- |
| Docker with Compose v2 (`docker compose version`) | running the service |
| `make`, `git` | every `make` target below |
| `python3`, `curl` | `make vault-import` and the other vault targets |
| Go 1.25 or newer (`go version`) | building `obs-cli` only. Not needed if you only call the REST or MCP API |

## Quick start (Docker, local)

Run everything from a clone of this repository.

```bash
git clone https://github.com/foolzzz/obs-srv.git && cd obs-srv
```

### 1. Create a caller token

A caller is one client of the service: each agent CLI or service gets its own caller and token, and the caller name becomes the git commit author of that client's writes. The config file stores only the token's SHA-256; the client keeps the token itself.

`make docker` builds the image (`obs-srv:local`, or the tag in `OBS_IMAGE` if you set one); the first build takes a few minutes. To use the published image instead, skip `make docker` and run `docker pull ghcr.io/foolzzz/obs-srv:vX.Y.Z` (a release tag, see the [Releases page](https://github.com/foolzzz/obs-srv/releases)), then `export OBS_IMAGE=ghcr.io/foolzzz/obs-srv:vX.Y.Z` in every shell that runs the commands below, and start the service with `docker compose -f deploy/compose/docker-compose.yaml up -d --no-build` instead of `make compose-up` (which passes `--build` and would rebuild the image from source). Then generate a token and write the config with its hash:

```bash
make docker
out=$(docker run --rm "${OBS_IMAGE:-obs-srv:local}" gen-token)
OBS_API_KEY=$(printf '%s\n' "$out" | awk '/^token:/ {print $2}')
SHA=$(printf '%s\n' "$out" | awk '/^sha256:/ {print $2}')
mkdir -p deploy/compose/config
cat > deploy/compose/config/config.yaml <<EOF
callers:
  - name: agent
    token_sha256: "$SHA"
allowed_hosts:
  - localhost
  - 127.0.0.1
allowed_origins: []
EOF
echo "$OBS_API_KEY"
```

The last line prints your token (43 characters). Save it now: it cannot be recovered from the hash, and it is the API key that `OBS_API_KEY` means everywhere below. `obs-cli login` (step 4) asks for it and stores it for you.

To add a caller later, run `gen-token` again, append another entry under `callers:` in `deploy/compose/config/config.yaml` (see [`deploy/config.example.yaml`](deploy/config.example.yaml) for all options, including zones), and run `docker compose -f deploy/compose/docker-compose.yaml restart obs-srv`.

### 2. Start the service: pick ONE of these

The vault lives in a Docker named volume (`obssrv_obs-srv-vault`), not in a host directory. The port is published on `127.0.0.1` only.

**A. Start with an empty vault**

```bash
make compose-up
```

This builds the image if needed (`up -d --build`) and starts the service. An empty volume becomes a new git repository.

**B. Start from an existing vault (a directory of Markdown files, with or without `.git`)**

```bash
make vault-import SRC=/path/to/your/vault
```

This creates the volume, copies `SRC` in (hidden directories and `.git` included), starts the service itself, and waits until it is ready. Do not run `make compose-up` first: the volume would no longer be empty and the import is refused with `volume ... already has content; re-run with FORCE=1`. `FORCE=1` deletes whatever is in the volume and replaces it with `SRC`, so use it only when that is what you want. To try the service with sample notes, use `SRC=testdata/vault`.

Stop the service with `make compose-down`; the volume stays. Export, backup and restore: [Deploying obs-srv](docs/deploy.md).

### 3. Install obs-cli

**Download a release.** Pick the archive for your OS and CPU on the [Releases page](https://github.com/foolzzz/obs-srv/releases): `obs-srv_<version>_<os>_<arch>.tar.gz` with `os` `linux` or `darwin` and `arch` `amd64` or `arm64`. Each archive holds `obs-srv`, `obs-cli`, this README, `LICENSE` and `skills/`. Example for macOS on Apple silicon (replace `TAG` with a release tag such as `v0.1.0`, and the platform to match your machine):

```bash
TAG=vX.Y.Z; VER=${TAG#v}; PLATFORM=darwin_arm64
curl -fLO "https://github.com/foolzzz/obs-srv/releases/download/$TAG/obs-srv_${VER}_${PLATFORM}.tar.gz"
curl -fLO "https://github.com/foolzzz/obs-srv/releases/download/$TAG/SHA256SUMS"
grep "_${PLATFORM}.tar.gz" SHA256SUMS | shasum -a 256 -c -     # on Linux: sha256sum -c -
tar -xzf "obs-srv_${VER}_${PLATFORM}.tar.gz"
cd "obs-srv_${VER}_${PLATFORM}"
mkdir -p ~/.local/bin && cp obs-cli ~/.local/bin/    # add obs-srv too for a native run
export PATH="$PATH:$HOME/.local/bin"                 # add this line to your shell profile too
obs-cli --help
```

With the GitHub CLI: `gh release download "$TAG" -R foolzzz/obs-srv -p "*_${PLATFORM}.tar.gz" -p SHA256SUMS`. The shasum line must print `OK`. Copy `skills/` from the extracted folder as described under "Connect AI agents".

The macOS binaries are not notarized. A file downloaded with a browser may be quarantined and refuse to start; clear it with `xattr -d com.apple.quarantine obs-cli obs-srv`. Downloads with `curl` or `gh` are not quarantined.

**Or build from source.**

```bash
go install github.com/foolzzz/obs-srv/cmd/obs-cli@latest
export PATH="$PATH:$(go env GOPATH)/bin"   # add this line to your shell profile too
obs-cli --help
which obs-cli
```

If your Go is older than 1.25, `go install` prints `requires go >= 1.25.0; switching to go1.x` and downloads a newer toolchain automatically (needs network access; set `GOTOOLCHAIN=local` to forbid that and upgrade Go instead). `--help` prints the command list and exits 0. `which obs-cli` must print the binary you just installed; if an older `obs-cli` earlier on PATH shadows it, put `$(go env GOPATH)/bin` first. Alternatively, from the clone run `make build` and put `bin/obs-cli` on your PATH (for example `cp bin/obs-cli /usr/local/bin/`). The `obs-cli` inside the Docker image is a Linux binary: `docker cp` is fine on a Linux host, but it does not run on macOS.

Whichever way you installed it, finish with `obs-cli login` (step 4).

### 4. Point obs-cli at the service

Run the login command. It asks for the URL and the API key (typed without echo), checks them against the server and saves them:

```bash
obs-cli login
```

It saves the key to `~/.config/obs-cli/<vault>.key` (mode 0600) and an entry to `~/.config/obs-cli/config.yaml`. Options: `--vault NAME` (entry name, default `default`), `--url URL`, and `--api-key-stdin` to read the key from stdin without any prompt (for scripts: `printf '%s' "$OBS_API_KEY" | obs-cli login --url http://127.0.0.1:8080 --api-key-stdin`). The key is never accepted as an argument and never printed. `obs-cli logout [--vault NAME]` removes an entry and its key file. A command run in a terminal with nothing configured offers to start `login` for you; agents and scripts get an error instead and never a prompt.

Or, with environment variables (`OBS_API_KEY` is the key printed by `gen-token`, never the sha256):

```bash
export OBS_URL=http://127.0.0.1:8080     # use your OBS_PORT if you changed it
export OBS_API_KEY='<the key>'
```

Or write the config file yourself, `~/.config/obs-cli/config.yaml` (or `$XDG_CONFIG_HOME/obs-cli/config.yaml`):

```yaml
default: local            # entry used when --vault is not given
vaults:
  local:                  # pick another entry with: obs-cli --vault NAME ...
    url: http://127.0.0.1:8080
    api_key_file: ~/.config/obs-cli/local.key     # file with the API key, chmod 600
  # api_key_cmd runs through `sh -c` and prints the key, for example a macOS keychain item:
  # work:
  #   url: https://notes.example.com
  #   api_key_cmd: security find-generic-password -s obs-srv -w
```

Each entry takes `url` plus one of `api_key` (plain text, discouraged), `api_key_file`, or `api_key_cmd`. Precedence: command-line flags, then `OBS_URL`/`OBS_API_KEY`, then the config file. `--vault NAME` selects a config entry and wins over the environment. Avoid `--api-key` (it shows in process lists).

Renamed settings: this client used to call the key a token. `OBS_TOKEN`, `--token` and the entry keys `token`, `token_file` and `token_cmd` still work; `OBS_API_KEY` wins when both environment variables are set, and an entry that mixes old and new key names is rejected.

### 5. Verify

```bash
curl -s http://127.0.0.1:8080/readyz        # expect: {"status":"ok"}
obs-cli status                              # expect: server version, note count, caller "agent"
```

Optional MCP check (expect an `initialize` result naming `obs-srv`):

```bash
curl -s http://127.0.0.1:8080/mcp \
  -H "Authorization: Bearer $OBS_API_KEY" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"check","version":"0"}}}'
```

If a step fails, see [Troubleshooting](#troubleshooting).

## Connect AI agents

Give every client its own caller and API key (for example `claude-code`, `codex`, `looper`), so each one is audited and revocable separately. The examples below use `$OBS_API_KEY` for the key of that client.

### Option 1: the obs-cli skill

Copy the folder [`skills/obs-cli`](skills/obs-cli/SKILL.md) into the agent's skills directory:

| Agent | Directory |
| --- | --- |
| Claude Code | `~/.claude/skills/obs-cli/` |
| Codex | `~/.codex/skills/obs-cli/` |
| Agents that read the shared directory | `~/.agents/skills/obs-cli/` |

```bash
# from the repository root; run the lines for the agents you use
mkdir -p ~/.claude/skills && cp -R skills/obs-cli ~/.claude/skills/    # Claude Code
mkdir -p ~/.codex/skills && cp -R skills/obs-cli ~/.codex/skills/      # Codex
mkdir -p ~/.agents/skills && cp -R skills/obs-cli ~/.agents/skills/    # shared directory
ls ~/.claude/skills/obs-cli/SKILL.md                                   # expect the file
```

The agent then runs `obs-cli`, so `obs-cli` must be on its PATH and configured (steps 3 and 4; the config file is the most reliable way, because it does not depend on the agent's environment).

### Option 2: MCP

The endpoint is streamable HTTP at `http://127.0.0.1:<port>/mcp` with the header `Authorization: Bearer <token>`.

```bash
# Claude Code: user scope (all your projects) or local scope (this project, private to you)
claude mcp add --transport http obs http://127.0.0.1:8080/mcp \
  --header "Authorization: Bearer $OBS_API_KEY" --scope user
claude mcp list        # expect: obs: http://127.0.0.1:8080/mcp (HTTP) - ✔ Connected

# Codex (the variable must be set in the environment Codex runs in)
codex mcp add obs --url http://127.0.0.1:8080/mcp --bearer-token-env-var OBS_API_KEY
```

With `--scope project` Claude Code writes `.mcp.json` into the project and lists the server as "Pending approval" until you start `claude` there and approve it once; user and local scope connect immediately.

Any other MCP client needs only the URL and that header. The tools:

| Tool | What it does |
| --- | --- |
| `obs_status` | Version, note counts, read-only flag, current caller |
| `obs_search` | Keyword search, or `mode: obsidian` for Obsidian search syntax |
| `obs_grep` | RE2 regular-expression search over lines |
| `obs_ls` | List files by glob with title, kind, summary |
| `obs_read` | Read notes by path or link text; returns the sha256 needed for edits |
| `obs_backlinks`, `obs_outlinks` | Links to a note, links from a note |
| `obs_resolve` | Resolve a link text to a note and list candidates |
| `obs_tags` | All tags with counts and notes |
| `obs_lint` | Broken links, missing frontmatter, stale inbox, recent external commits |
| `obs_apply` | Write, edit, append, prepend, mv, rm, property and task changes as one atomic commit |
| `obs_outline` | Headings of a note |
| `obs_aliases` | All frontmatter aliases |
| `obs_orphans`, `obs_deadends` | Files nothing links to, notes that link to nothing |
| `obs_folders` | Folders with file and note counts |
| `obs_properties` | Frontmatter properties, counts and types |
| `obs_tasks` | Checkbox tasks with path, line and status |
| `obs_history` | Git history of a file |
| `obs_history_read` | A file's content at a commit |
| `obs_history_diff` | Diff of a file between two commits |
| `obs_wordcount` | Word and character counts |
| `obs_templates`, `obs_template_read` | List templates, read one with variables resolved |
| `obs_daily` | Daily note path for a date and its template |
| `obs_bases`, `obs_base_views`, `obs_base_query` | List `.base` files and their views, evaluate a view |
| `obs_whoami` | The key's user, name, expiry and the spaces it can use, with their descriptions |

### One API key per agent

Give every agent its own key. Commits then name the agent's user and key, each key is bound only to the spaces that agent needs, and one key can be revoked without touching the others.

1. Create a key per agent (each command prints its key once; see [Administration](#administration) for the admin key):

   ```bash
   make admin ARGS="user add me"
   make admin ARGS="key add --user me --name claude-code --space default"
   make admin ARGS="key add --user me --name codex --space default"
   ```

2. Store each key under its own obs-cli entry; paste the matching key at the prompt:

   ```bash
   obs-cli login --vault claude-code --url http://127.0.0.1:8080
   obs-cli login --vault codex --url http://127.0.0.1:8080
   ```

3. Tell each agent which entry to use with `OBS_VAULT`, set in the environment the agent gives its shell commands. The key stays in its file and never appears in the agent's configuration:

   | Agent | Setting |
   | --- | --- |
   | Claude Code | `~/.claude/settings.json`: `"env": {"OBS_VAULT": "claude-code"}` |
   | Codex | `~/.codex/config.toml`: `[shell_environment_policy]` with `set = { OBS_VAULT = "codex" }` |
   | Other agents | Whatever sets environment variables for the agent's commands |

   `obs-cli whoami` run by the agent shows which key it uses. `--vault` on the command line still wins over `OBS_VAULT`, and `OBS_VAULT` wins over `OBS_URL`/`OBS_API_KEY`.

4. For MCP, put each agent's own key in its MCP entry: `--header "Authorization: Bearer <key>"` for Claude Code, and for Codex `--bearer-token-env-var` naming a variable that holds that agent's key.

Agents that run as the same operating-system user can read each other's key files. Separate keys give attribution, per-agent spaces and independent revocation; they do not isolate agents that share an account.

## Using obs-cli

Paths are full vault paths from the vault root, always including the top folder (there is no implicit prefix). The examples below run as written against the sample vault from `testdata/vault`, whose notes live under `codex-mem/`; with your own vault, use your own paths.

```bash
obs-cli status                                        # server, note count, who you are
obs-cli search sourdough proof                        # keyword search, best matches first
obs-cli search --obsidian 'tag:#cooking path:codex-mem/cooking "tomato" -draft'   # Obsidian operators (finds pasta.md)
obs-cli read codex-mem/cooking/sourdough.md           # header line carries sha256=<hash>
obs-cli edit codex-mem/cooking/sourdough.md --sha <hash> --old 'proof for 12 hours' --new 'proof for 14 hours' -m "longer proof"
obs-cli append codex-mem/cooking/pasta.md --heading Steps --text '2. Drain and add the sauce.' -m "add a step"   # no sha needed
obs-cli apply changes.json -m "new note plus index entry"    # several files, one atomic commit
obs-cli backlinks codex-mem/cooking/pasta.md          # who links here (sourdough.md does)
obs-cli tasks --todo                                  # open checkbox tasks
obs-cli history codex-mem/cooking/sourdough.md        # git log of the file
```

`edit` and `append` fail with exit code 4 when the path does not exist; `edit` fails with exit code 3 when the sha256 is stale or the old text is not found exactly once.

`apply` takes `{"ops":[{"op":"write","path":"a.md","sha256":"","content":"..."},{"op":"append","path":"index.md","text":"- [[a]]"}]}`. Every write needs `-m` (the commit message). A write to an existing file needs the sha256 from your last read. Add `--json` for machine-readable output. The full command list is `obs-cli --help`; `obs-cli <command> --help` shows one command. The complete agent-facing guide is [`skills/obs-cli/SKILL.md`](skills/obs-cli/SKILL.md).

Exit codes: `0` ok, `1` other error, `2` usage or missing configuration, `3` conflict (the file changed since you read it, or it already exists: re-read, redo the change, retry), `4` not found.

## Administration

Spaces, users and API keys are managed through the admin interface instead of by editing the config file. It is a second HTTP listener (`OBS_ADMIN_LISTEN`, off in the binary) on port 6066. The compose file publishes it on the host's loopback address only, `127.0.0.1:6066` (`OBS_ADMIN_PORT` changes the host port), so a plain `obs-cli admin ...` on your machine reaches it. On Kubernetes it listens on the pod's loopback and you reach it with `kubectl port-forward pod/obs-srv-0 6066`.

Two kinds of credential open only this interface (neither can read a single note, and an API key cannot open it): an **admin account** (a name and a password, for people at a terminal) and an **admin key** (for automation). A fresh server has the account `admin` with a random initial password that you read from a file, and the first login forces a new password. The admin interface cannot create or read credentials, apart from the login and password-change calls below.

**First login (initial account).** When the config is fresh (the admin interface is enabled, and there is no admin key, no admin account, and neither an `admins` nor an `admin_accounts` key in the file), the server creates the account `admin` at startup with a random 32-character initial password (`must_change_password: true`; only the bcrypt hash goes into the config, with the history commit `admin.account.default admin` by `local`). The plaintext is written once to the file `initial-admin-password` next to the config file (mode 0600, written atomically, never committed to the history, never logged: the log line names the path only). Read it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /etc/obs-srv/initial-admin-password` (on Kubernetes `kubectl exec obs-srv-0 -- cat /vault/.obs-srv/initial-admin-password`; with `obs-srv` run on the host, the file sits next to the config file), then:

```bash
obs-cli admin login      # asks for the account (default admin) and the password, then for a new password twice
```

The password file is readable by whoever can read the config directory; it is deleted as soon as the password is changed with `passwd` or `admin-password reset`, so change it right after the first start. The new password needs at least 12 characters and must differ from the old (initial) one; it is stored as a bcrypt hash (cost 12) in `admin_accounts`. A session token (`obsadm_...`, 12 hours, kept only in the server's memory and lost on a restart) is saved to `~/.config/obs-cli/admin.key` with mode 0600; when it runs out, `obs-cli admin ...` offers to log in again on a terminal, and exits 2 with a hint elsewhere. While an account must still change its password, its sessions can call only `whoami` and `passwd` (everything else answers 403 `password_change_required`).

```bash
obs-cli admin passwd                         # old password, then the new one twice; ends the account's other sessions
printf '%s\n' "$PW" | obs-cli admin login --url http://127.0.0.1:6066 --password-stdin [--name admin]   # scripts
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-password reset --name admin   # lost password
```

`obs-srv admin-password reset --name NAME [--config PATH] [--stdin]` runs where the config file is (like `admin-key`, and only as the file's owner): it reads the new password twice from the terminal (or one line from stdin with `--stdin`), applies the same rules, creates the account if it is missing, clears `must_change_password`, and a running server applies it within 5 seconds and ends that account's sessions. The initial account is not created again once the file has an `admins` or `admin_accounts` key, even an empty one.

**Admin keys** stay available for automation. The first one is made where the config file is. The key is shown once and expires in 90 days unless you choose another time (`--expires 30d` or `--expires 2027-03-01`, at most 365 days); the config stores only its hash. Either run it inside the container, which works everywhere:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key gen --name me
```

or, on macOS with Docker Desktop (the host user owns the config directory there), run the binary on the host against the mounted config:

```bash
make build
bin/obs-srv admin-key gen --name me --config deploy/compose/config/config.yaml
```

On Linux use the first form: the config directory is owned by uid 10001 and `obs-srv admin-key` refuses to run as another user. The server accepts the new key within 5 seconds. Then save it (checked against the server first, stored with mode 0600):

```bash
printf '%s' "$KEY" | obs-cli admin login --url http://127.0.0.1:6066 --api-key-stdin
```

`OBS_ADMIN_URL`, `OBS_ADMIN_KEY` (a key or a session token) and `OBS_ADMIN_KEY_FILE` override the saved entry; `obs-cli admin logout` forgets it; `obs-cli admin whoami` shows whether you are an account (and when the session ends) or a key. Then:

```bash
obs-cli admin user add bot
obs-cli admin key add --user bot --name main --space default     # prints the API key once
obs-cli admin key list                                           # never shows keys or hashes
obs-cli admin key revoke --user bot --name main                  # the key stops working at once
obs-cli admin audit                                              # who changed what, when, from where
```

The commands are `login`, `logout`, `passwd`, `whoami`, `space add|update|remove|list`, `user add|disable|enable|list`, `key add|bind|unbind|revoke|list`, `audit`, `backup` and `archive` (`obs-cli admin help`). Every change is validated as a whole, written to the config file atomically and applied to the running server before the command returns; if the server cannot apply it, the file is put back. Removing a space stops serving it and leaves its data on disk. A config without a `spaces:` list serves one vault and cannot gain spaces until you list them in the file ([config keys](#configuration)). Legacy `callers` stay bound to the space named `default` only; a new space is never granted to them, and a config with `callers` needs a space named `default`.

**Backups.** `obs-cli admin backup --space default` downloads a git bundle of every ref of that space (`obs-srv-default-YYYY-MM-DD.bundle` in the current directory, or `-o FILE`), and `obs-cli admin archive --space default` a tar.gz of its directory, including the files git does not track (`inbox/`, `generated/`). Both are consistent: the server takes the space's write lock, writes the snapshot to a temporary file, releases the lock and then sends the file, so a slow download never blocks writers. Together they are a complete backup; copy them off the machine. They are logged and counted (`obs_admin_requests_total{op="backup"}`, `op="archive"`), and never enter the config history.

The config directory (`deploy/compose/config`) is a git repository the first admin change creates: one commit per change, authored by the admin key's or account's name, with the operation, the target and the source address in the message, never a key, password, token or hash (the diffs hold the config file, so they do hold the bcrypt and SHA-256 hashes: the directory is private to its owner). `obs-cli admin audit` reads it, and `git log -p` in that directory shows the diffs; restore an older file with `git checkout`. Failed attempts are only logged and counted (`obs_admin_requests_total`, `obs_admin_auth_failures_total`). Three failed attempts from one address in a minute (a wrong key or token, or a wrong login) block that address for five minutes: a failed attempt then gets 429, while a valid admin key or session always passes, and a login is refused without looking at the password. Residual risk: any local program (all of 127.0.0.0/8 and `::1` count as one address), or a web page that fires requests at the port, can trigger the block and so lock logins out for five minutes; admin keys and existing sessions keep working, as does `obs-srv admin-password reset` on the host. Failed password attempts are counted before the check, at most two bcrypt checks run at once, and a full limiter table counts as blocked for logins. The admin listener checks neither the `Host` nor the `Origin` header: where the port is reachable and the credentials are its protection.

On Kubernetes:

```bash
kubectl port-forward pod/obs-srv-0 6066          # keep this running in another terminal
obs-cli admin login                              # account admin and the initial password from the file, then a new password
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me   # optional: an admin key for automation
```

`OBS_ADMIN_ALLOW_PUBLISHED=true` is the only way to make `OBS_ADMIN_LISTEN` a non-loopback address (the compose file sets `0.0.0.0:6066` inside the container this way, because Docker can only publish a port that the process listens on from the container's own network). Without it a non-loopback address makes the server refuse to start, and with it the server logs a warning at startup. The risk: if that port is published on all interfaces, the admin API is exposed to the network, and the admin credentials and the three-failures-in-a-minute block are then its only protection. Publish it on a host loopback address only (`127.0.0.1:6066:6066`, as the compose file does), and keep it off Ingress and Service objects.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `error: unauthorized` / HTTP 401 | Wrong API key, or `OBS_API_KEY` holds the sha256 instead of the key, or the config hash is not the hash of that token. Re-run `gen-token`, update `token_sha256`, restart (`docker compose -f deploy/compose/docker-compose.yaml restart obs-srv`). Ten failures in a minute block your address for a minute |
| 403 `host not allowed` | The `Host` header is not in `allowed_hosts`. Add the host (with `:port` if it is not 80/443) to `deploy/compose/config/config.yaml` and restart |
| `address already in use` on `compose-up` | Port 8080 is taken. Use another port: `OBS_PORT=8090 make compose-up`, and `OBS_URL=http://127.0.0.1:8090` for the client. The same for the admin port 6066: `OBS_ADMIN_PORT=6067`, and `OBS_ADMIN_URL=http://127.0.0.1:6067` |
| `volume ... already has content; re-run with FORCE=1` | The volume already holds a vault (you started the service or imported before). `FORCE=1 make vault-import SRC=...` replaces its content; leave it off to keep what is there |
| obs-cli exit 3 | Conflict. Re-read the file, redo the edit on the new content, retry. Never retry with the old sha |
| obs-cli exit 2, "no API key configured" | Neither `OBS_URL`/`OBS_API_KEY` nor `~/.config/obs-cli/config.yaml` is set. Run `obs-cli login` (step 4) |
| Failures under 32+ parallel clients on macOS | Docker Desktop's port forwarding drops connections; it is not obs-srv. 1 to 8 clients are fine. See [docs/deploy.md](docs/deploy.md#macos-docker-desktop) |

Logs: `docker compose -f deploy/compose/docker-compose.yaml logs obs-srv` (add `-f` to follow). Logs never contain note content or tokens.

## Backup

`make vault-backup` writes a git bundle of the committed history; `make vault-archive` writes a tar of the whole volume, including the `inbox/` and `generated/` files git does not track. Together they are a complete backup, and the archive alone also restores everything. Copy them off the machine. Details and restore steps: [Deploying obs-srv](docs/deploy.md#backup).

## Kubernetes

The manifests set no namespace. They land in the namespace you pass to `kubectl`.

Edit `deploy/k8s/base/config.yaml` first: replace the placeholder hash, and uncomment the `obs-srv.<namespace>.svc` names for the namespace you use. Then render or apply the base:

```bash
kubectl kustomize deploy/k8s/base
kubectl apply -k deploy/k8s/base
```

The base is a StatefulSet (`obs-srv`, one replica) with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, a ClusterIP Service on port 8080, and Secret `obs-srv-config` generated from that file. The Secret is only the seed: an init container copies it to `/vault/.obs-srv/config.yaml` the first time, and the server runs on that copy, which the admin interface edits (a Secret mount is read-only). A later change of the Secret does not touch a volume that already has a config. The base config lists one explicit space, `default`, stored in `/vault/default`, so the config directory sits next to the spaces and never inside one; the server refuses a config file inside a space. See [Administration](#administration) and, for an install that keeps its notes at the claim root, [Deploying obs-srv](docs/deploy.md#upgrading-an-existing-cluster). Liveness is `/healthz`. Readiness is `/readyz`. The root filesystem is read-only. `/tmp` is an emptyDir. Requests are 100m CPU and 128Mi memory. Limits are 1 CPU and 512Mi.

The image is `obs-srv:latest` with `imagePullPolicy: IfNotPresent`. Before the Pod can start, load an image under that name onto the nodes (`kind load docker-image obs-srv:latest`), or use the published image `ghcr.io/foolzzz/obs-srv:<version>` or push your own to a registry, and set the name with kustomize `images:`. Details: [Deploying obs-srv](docs/deploy.md#image).

The claim uses the cluster's default StorageClass. With no default, apply `deploy/k8s/overlays/storage-class` after naming a class in it ([details](docs/deploy.md#storage-class)).

In-cluster clients send the Service name as `Host`, and each name must be in `allowed_hosts`: `obs-srv` is listed, and `obs-srv.<namespace>.svc` is the usual one to add. Ports are ignored. `obs-srv.<namespace>.svc.cluster.local` is a different name and gets 403 unless listed ([details](docs/deploy.md#in-cluster-access)).

The ingress overlay publishes `https://notes.example.com` and terminates TLS with Secret `obs-srv-tls` (a certificate for that host; the overlay does not create it). Before applying it, add `notes.example.com` to `allowed_hosts`. The base list does not include that host, and a `Host` header that is not listed is rejected.

Authentication failures are rate limited per client address (more than 10 in a minute blocks that address for a minute). Forwarded headers are ignored because clients can forge them, so behind an ingress every request appears to come from the ingress controller: repeated bad tokens from anyone briefly lock out all callers. Keep the ingress private (VPN or IP allow-list) if that matters for your setup.

```bash
kubectl kustomize deploy/k8s/overlays/ingress
kubectl apply -k deploy/k8s/overlays/ingress
```

Leave the overlay off to keep the Service inside the cluster.

`make k8s-vault-import SRC=<dir> SPACE=default` imports a tree into one space of the claim while the server is stopped (`FORCE=1` replaces an existing vault). `make k8s-vault-backup` and `make k8s-vault-archive` write a git bundle and a tar of that space. All three take `NS=<namespace>`. `make k8s-e2e` deploys the base to a kind cluster and checks it. See [Deploying obs-srv](docs/deploy.md#kubernetes).

## Configuration

The process reads environment variables. Caller tokens, host checks, and zones come from the YAML file at `OBS_CONFIG`.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_VAULT_DIR` | Vault directory | `/vault` |
| `OBS_LISTEN` | Listen address | `0.0.0.0:8080` |
| `OBS_CONFIG` | YAML config path. It must be writable (the admin interface edits it) and must not lie inside a space | `/etc/obs-srv/config.yaml` |
| `OBS_ADMIN_ALLOW_PUBLISHED` | `true` lets `OBS_ADMIN_LISTEN` be a non-loopback address (for a container whose port is published on a host loopback address only); a startup warning is logged. Anything else keeps the loopback-only refusal | `false` |
| `OBS_ADMIN_LISTEN` | Admin interface address: a loopback `host:port`, or `off`. Anything else is refused at startup. Compose sets `0.0.0.0:6066` (published on the host's loopback only), the StatefulSet `127.0.0.1:6066` | `off` |
| `OBS_READONLY` | Read-only: index and read APIs only. Writes return 403. Out-of-band edits are not committed | `false` |
| `OBS_SCAN_INTERVAL` | How often the vault is scanned (`time.ParseDuration`, for example `2s`) | `2s` |
| `OBS_EXTERNAL_QUIET` | How long out-of-band edits must stay unchanged before they are committed | `60s` |

| YAML key | Meaning |
| --- | --- |
| `callers` | List of `{name, token_sha256}`. At least one caller. `token_sha256` is 64 hex characters, the SHA-256 of the bearer token |
| `admins` | Admin keys, `{name, sha256, expires}`, `expires` required and at most 365 days ahead. Created only by `obs-srv admin-key gen`; never write them by hand |
| `admin_accounts` | Admin logins, `{name, password_bcrypt, must_change_password}`. On a fresh config (no `admins` and no `admin_accounts` key) the server creates `admin` with a random initial password written to `initial-admin-password` next to the config file (must change; the file is deleted when the password changes). Removing the last credential by hand: leave `admin_accounts: []` / `admins: []` in the file, or the next start creates the initial account again (`obs-srv admin-key revoke` leaves `admins: []` itself); `obs-cli admin passwd` and `obs-srv admin-password reset` change them. Never write them by hand |
| `allowed_hosts` | `Host` header allow-list. Each entry is a host or `host:port`. Empty means localhost names only |
| `allowed_origins` | `Origin` header allow-list. A request that sends any other `Origin` is rejected |
| `zones` | Optional zone rules: path prefix, write policy, whether the zone is in the default search. Omit to use the built-in zones |
| `max_read_bytes` | Cap on a single read response. Default 262144 (256 KiB) |
| `external_author` | Git author for commits of out-of-band edits. Default `external` |

The client reads `OBS_URL` (service base URL) and `OBS_API_KEY` (the API key, not the hash).

Compose interpolates these. Only `OBS_READONLY` is passed into the process (the compose file sets the listener variables itself). The vault is the named volume, not a host path.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_PORT` | Loopback port on the host | `8080` |
| `OBS_ADMIN_PORT` | Loopback port on the host for the admin interface (use it as `OBS_ADMIN_URL=http://127.0.0.1:<port>`) | `6066` |
| `OBS_READONLY` | Passed through to the process | `false` |
| `OBS_CONFIG_DIR` | Host directory that holds `config.yaml`, mounted read-write at `/etc/obs-srv` (the admin interface edits the file there; a single-file mount would not see an editor's save) | `deploy/compose/config` |
| `OBS_IMAGE` | Image tag compose runs | `obs-srv:local` |

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. `/metrics` is Prometheus text, served on its own listener (`OBS_METRICS_LISTEN`, default `off`; compose sets `127.0.0.1:9464` inside the container, the StatefulSet `0.0.0.0:9464`), not on the API port. `/readyz` answers 503 without naming the space that is not ready; the reason is in the log.

The image runs `git config --system --add safe.directory /vault` so git accepts `/vault` when its owner is not the process uid. The named volume is chowned to uid 10001, which is the process uid. If you change `OBS_VAULT_DIR`, mark the new path safe as well.

## Make

From the repository root, `make all` runs `fmt-check`, `vet`, `lint` (`staticcheck`), `test` (`go test -race ./...`), and `build` (both binaries under `bin/`). Other targets: `docker` (image `obs-srv:local`, or `OBS_IMAGE`), `compose-up`, `compose-down`, `k8s-render`, `k8s-e2e`, `k8s-vault-import` (`SRC`, optional `SPACE`, `FORCE=1`, `NS`), `k8s-vault-backup` and `k8s-vault-archive` (optional `OUT`, `SPACE`, `NS`), `vault-import` (`SRC`, optional `FORCE=1`), `vault-export` (`DEST`), `vault-backup` (optional `OUT`), `vault-status`. All the `vault-*` and `k8s-vault-*` targets take `SPACE=<name>` to act on `/vault/<name>` instead of the volume root.

## Further reading

- [Deploying obs-srv](docs/deploy.md): named volume, import and export, git-bundle backup and restore, upgrade, Kubernetes claim, native binary.
- [Development guide](docs/dev.md): layout, contracts, tests, and the PR checklist.
- [Design document](docs/2026-11-30-obs-srv-erd.md): full design.
- [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian): where obs-srv deliberately behaves differently.

## License

MIT, see [LICENSE](LICENSE).
