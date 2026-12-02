# obs-srv

obs-srv is a headless HTTP service for an Obsidian-compatible Markdown vault. It serves the vault over a JSON REST API and a streamable HTTP MCP endpoint, and ships the `obs-cli` client. Notes stay files in a git repository: the service indexes them, enforces space write rules, and records API writes and settled out-of-band edits as commits.

This README takes you from a clean machine to an AI agent that reads and writes the vault. For what obs-srv does differently from Obsidian itself, see [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian).

## Prerequisites

| Tool | Needed for |
| --- | --- |
| Docker with Compose v2 (`docker compose version`) | running the service locally |
| `curl`, `tar` | downloading and unpacking a release |
| `kubectl` | running it on Kubernetes instead |

Everything below uses the released binaries and the published image. There is no `make` step and no Go toolchain in this path; building from source is a short section at the end ([Build from source](#build-from-source)).

## Quick start (Docker, from a release)

### 1. Download the release

Pick the archive for your OS and CPU on the [Releases page](https://github.com/foolzzz/obs-srv/releases): `obs-srv_<version>_<os>_<arch>.tar.gz` with `os` `linux` or `darwin` and `arch` `amd64` or `arm64`. Each archive holds `obs-srv`, `obs-cli`, this README, `LICENSE`, `skills/` and `deploy/` (the compose file, a config example and the Kubernetes manifests). Example for macOS on Apple silicon (replace `TAG` with a release tag such as `v0.1.0`, and the platform to match your machine):

```bash
TAG=vX.Y.Z; VER=${TAG#v}; PLATFORM=darwin_arm64
curl -fLO "https://github.com/foolzzz/obs-srv/releases/download/$TAG/obs-srv_${VER}_${PLATFORM}.tar.gz"
curl -fLO "https://github.com/foolzzz/obs-srv/releases/download/$TAG/SHA256SUMS"
grep "_${PLATFORM}.tar.gz" SHA256SUMS | shasum -a 256 -c -     # on Linux: sha256sum -c -
tar -xzf "obs-srv_${VER}_${PLATFORM}.tar.gz"
cd "obs-srv_${VER}_${PLATFORM}"
mkdir -p ~/.local/bin && cp obs-cli obs-srv ~/.local/bin/
export PATH="$PATH:$HOME/.local/bin"                 # add this line to your shell profile too
obs-cli --help
```

With the GitHub CLI: `gh release download "$TAG" -R foolzzz/obs-srv -p "*_${PLATFORM}.tar.gz" -p SHA256SUMS`. The shasum line must print `OK`. Stay in the extracted folder for the next steps: the compose file is `deploy/compose/docker-compose.yaml` and it pulls the image `ghcr.io/foolzzz/obs-srv:$OBS_VERSION`. Copy `skills/` as described under "Connect AI agents".

The macOS binaries are not notarized. A file downloaded with a browser may be quarantined and refuse to start; clear it with `xattr -d com.apple.quarantine obs-cli obs-srv`. Downloads with `curl` or `gh` are not quarantined.

### 2. Write the config

The server needs at least one key before it starts, so the config carries a first API key (a caller named `agent`). The config stores only the key's SHA-256; you keep the key itself. `obs-srv gen-token` prints both:

```bash
export OBS_VERSION=$TAG
out=$(obs-srv gen-token)
OBS_API_KEY=$(printf '%s\n' "$out" | awk '/^token:/ {print $2}')
SHA=$(printf '%s\n' "$out" | awk '/^sha256:/ {print $2}')
mkdir -p deploy/compose/config
cat > deploy/compose/config/config.yaml <<EOF
vaults:
  - name: default
    description: General knowledge and memory
callers:
  - name: agent
    token_sha256: "$SHA"
EOF
echo "$OBS_API_KEY"
```

The last line prints your first API key (43 characters). Save it now: it cannot be recovered from the hash, and it is the key `obs-cli login` asks for in step 5. The vault `default` lives in the volume at `/vault/default`; a legacy `callers` entry is bound to that vault only. See [`deploy/config.example.yaml`](deploy/config.example.yaml) for all options, including spaces. Later keys and vaults are managed with `obs-cli admin` (next steps), not by editing this file.

### 3. Start the service

```bash
docker compose -f deploy/compose/docker-compose.yaml up -d
```

The vault lives in a Docker named volume (`obssrv_obs-srv-vault`), not in a host directory. The API port is published on `127.0.0.1:8080` and the admin port on `127.0.0.1:6066`, both host loopback only. Check it:

```bash
curl -s http://127.0.0.1:8080/readyz        # expect: {"status":"ok"}
```

Stop the service with `docker compose -f deploy/compose/docker-compose.yaml down`; the volume stays. Upgrading is a new `OBS_VERSION` and `up -d` again.

### 4. Create an admin key and import your notes

An admin key opens only the admin interface (vaults, users, API keys, import, backups); it cannot read a note. It is created where the config file is, inside the container:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key gen --name me
obs-cli admin login            # paste the key (typed without echo); it is checked, then saved
```

Then bring in an existing vault (a directory of Markdown files, with or without `.git`; hidden directories are included) and add more vaults and keys if you want them:

```bash
obs-cli admin import --vault default ~/my-vault
obs-cli admin vault add recipes --description "Recipes and menus"
obs-cli admin user add alice
obs-cli admin key add --user alice --name laptop --vault default --vault recipes   # prints the key once
obs-cli admin vault list                                                           # size, notes, head commit, readiness
```

A vault must be empty to import into it; `--force` replaces one that has content and keeps the old content in a directory next to it on the server (the command says where). To try the service with sample notes, import the `testdata/vault` directory of a clone of this repository. More on the admin commands, backups and the security model: [Administration](#administration).

### 5. Point obs-cli at the service

Run the login command. It asks for the URL and the API key (typed without echo), checks them against the server and saves them:

```bash
obs-cli login
```

It saves the key to `~/.config/obs-cli/<profile>.key` (mode 0600) and an entry to `~/.config/obs-cli/config.yaml`. Options: `--profile NAME` (entry name, default `default`), `--url URL`, and `--api-key-stdin` to read the key from stdin without any prompt (for scripts: `printf '%s' "$OBS_API_KEY" | obs-cli login --url http://127.0.0.1:8080 --api-key-stdin`). The key is never accepted as an argument and never printed. `obs-cli logout [--profile NAME]` removes an entry and its key file. A command run in a terminal with nothing configured offers to start `login` for you; agents and scripts get an error instead and never a prompt.

Or, with environment variables (`OBS_API_KEY` is the key printed by `gen-token` or by `admin key add`, never the sha256):

```bash
export OBS_URL=http://127.0.0.1:8080     # use your OBS_PORT if you changed it
export OBS_API_KEY='<the key>'
```

Or write the config file yourself, `~/.config/obs-cli/config.yaml` (or `$XDG_CONFIG_HOME/obs-cli/config.yaml`):

```yaml
default: local            # entry used when --profile is not given
profiles:
  local:                  # pick another entry with: obs-cli --profile NAME ...
    url: http://127.0.0.1:8080
    api_key_file: ~/.config/obs-cli/local.key     # file with the API key, chmod 600
  # api_key_cmd runs through `sh -c` and prints the key, for example a macOS keychain item:
  # work:
  #   url: https://notes.example.com
  #   api_key_cmd: security find-generic-password -s obs-srv -w
```

Each entry takes `url` plus one of `api_key` (plain text, discouraged), `api_key_file`, or `api_key_cmd`. Precedence: command-line flags, then `OBS_URL`/`OBS_API_KEY`, then the config file. `--profile NAME` selects a config entry and wins over the environment. Avoid `--api-key` (it shows in process lists).

Renamed settings: this client used to call the key a token. `OBS_TOKEN`, `--token` and the entry keys `token`, `token_file` and `token_cmd` still work; `OBS_API_KEY` wins when both environment variables are set, and an entry that mixes old and new key names is rejected. Config entries used to be called vaults: a config file that has `vaults:` instead of `profiles:` still works (`profiles:` wins when both are present), and `login` and `logout` rewrite it as `profiles:`. `--vault` and `OBS_VAULT` now name the vault to work on, so replace an `OBS_VAULT` that picks an entry with `OBS_PROFILE`.

### 6. Verify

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
# from the extracted release folder; run the lines for the agents you use
mkdir -p ~/.claude/skills && cp -R skills/obs-cli ~/.claude/skills/    # Claude Code
mkdir -p ~/.codex/skills && cp -R skills/obs-cli ~/.codex/skills/      # Codex
mkdir -p ~/.agents/skills && cp -R skills/obs-cli ~/.agents/skills/    # shared directory
ls ~/.claude/skills/obs-cli/SKILL.md                                   # expect the file
```

The agent then runs `obs-cli`, so `obs-cli` must be on its PATH and configured (steps 1 and 5; the config file is the most reliable way, because it does not depend on the agent's environment).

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
| `obs_whoami` | The key's user, name, expiry and the vaults it can use, with their descriptions |

### One API key per agent

Give every agent its own key. Commits then name the agent's user and key, each key is bound only to the vaults that agent needs, and one key can be revoked without touching the others.

1. Create a key per agent (each command prints its key once; see [Administration](#administration) for the admin key):

   ```bash
   obs-cli admin user add me
   obs-cli admin key add --user me --name claude-code --vault default
   obs-cli admin key add --user me --name codex --vault default
   ```

2. Store each key under its own obs-cli entry; paste the matching key at the prompt:

   ```bash
   obs-cli login --profile claude-code --url http://127.0.0.1:8080
   obs-cli login --profile codex --url http://127.0.0.1:8080
   ```

3. Tell each agent which entry to use with `OBS_PROFILE`, set in the environment the agent gives its shell commands. The key stays in its file and never appears in the agent's configuration:

   | Agent | Setting |
   | --- | --- |
   | Claude Code | `~/.claude/settings.json`: `"env": {"OBS_PROFILE": "claude-code"}` |
   | Codex | `~/.codex/config.toml`: `[shell_environment_policy]` with `set = { OBS_PROFILE = "codex" }` |
   | Other agents | Whatever sets environment variables for the agent's commands |

   `obs-cli whoami` run by the agent shows which key it uses. `--profile` on the command line still wins over `OBS_PROFILE`, and `OBS_PROFILE` wins over `OBS_URL`/`OBS_API_KEY`.

4. For MCP, put each agent's own key in its MCP entry: `--header "Authorization: Bearer <key>"` for Claude Code, and for Codex `--bearer-token-env-var` naming a variable that holds that agent's key.

Agents that run as the same operating-system user can read each other's key files. Separate keys give attribution, per-agent vaults and independent revocation; they do not isolate agents that share an account.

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

Vaults, users and API keys are managed through the admin interface instead of by editing the config file. It is a second HTTP listener (`OBS_ADMIN_LISTEN`, off in the binary) on port 6066. The compose file publishes it on the host's loopback address only, `127.0.0.1:6066` (`OBS_ADMIN_PORT` changes the host port), so a plain `obs-cli admin ...` on your machine reaches it. On Kubernetes it listens on the pod's loopback and you reach it with `kubectl port-forward pod/obs-srv-0 6066`.

Two kinds of credential open only this interface (neither can read notes through the main API, and an API key cannot open it; but `obs-cli admin backup` and `archive` hand an admin every vault's full content, and each such read is audited): an **admin account** (a name and a password, for people at a terminal) and an **admin key** (for automation). A fresh server has the account `admin` with a random initial password that you read from a file, and the first login forces a new password. The admin interface cannot create or read credentials, apart from the login and password-change calls below.

**First login (initial account).** When the config is fresh (the admin interface is enabled, and there is no admin key, no admin account, and neither an `admins` nor an `admin_accounts` key in the file), the server creates the account `admin` at startup with a random 32-character initial password (`must_change_password: true`; only the bcrypt hash goes into the config, with the history commit `admin.account.default admin` by `local`). The plaintext is written once to the file `initial-admin-password` next to the config file (mode 0600, written atomically, never committed to the history, never logged: the log line names the path only). Read it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /etc/obs-srv/initial-admin-password` (on Kubernetes `kubectl exec obs-srv-0 -- cat /vault/.obs-srv/initial-admin-password`; with `obs-srv` run on the host, the file sits next to the config file), then:

```bash
obs-cli admin login      # asks for the account (default admin) and the password, then for a new password twice
```

The password file is readable by whoever can read the config directory; it is deleted as soon as the password is changed with `passwd` or `admin-password reset`, so change it right after the first start. The new password needs at least 12 characters and must differ from the old (initial) one; it is stored as a bcrypt hash (cost 12) in `admin_accounts`. A session token (`obsadm_...`, 12 hours, kept only in the server's memory and lost on a restart) is saved to `~/.config/obs-cli/.admin.key` with mode 0600; when it runs out, `obs-cli admin ...` offers to log in again on a terminal, and exits 2 with a hint elsewhere. While an account must still change its password, its sessions can call only `whoami` and `passwd` (everything else answers 403 `password_change_required`).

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

or, on macOS with Docker Desktop (the host user owns the config directory there), run the `obs-srv` binary from the release on the host against the mounted config:

```bash
obs-srv admin-key gen --name me --config deploy/compose/config/config.yaml
```

On Linux use the first form: the config directory is owned by uid 10001 and `obs-srv admin-key` refuses to run as another user. The server accepts the new key within 5 seconds. Then save it (checked against the server first, stored with mode 0600):

```bash
printf '%s' "$KEY" | obs-cli admin login --url http://127.0.0.1:6066 --api-key-stdin
```

`OBS_ADMIN_URL`, `OBS_ADMIN_KEY` (a key or a session token) and `OBS_ADMIN_KEY_FILE` override the saved entry; `obs-cli admin logout` forgets it; `obs-cli admin whoami` shows whether you are an account (and when the session ends) or a key. Then:

```bash
obs-cli admin user add bot
obs-cli admin key add --user bot --name main --vault default     # prints the API key once
obs-cli admin key list                                           # never shows keys or hashes
obs-cli admin key revoke --user bot --name main                  # the key stops working at once
obs-cli admin audit                                              # who changed what, when, from where
```

The commands are `login`, `logout`, `passwd`, `whoami`, `vault add|update|remove|list`, `user add|disable|enable|list`, `key add|bind|unbind|revoke|list`, `audit`, `import`, `backup` and `archive` (`obs-cli admin help`). Every change is validated as a whole, written to the config file atomically and applied to the running server before the command returns; if the server cannot apply it, the file is put back. `vault list` shows, per vault, whether it is ready, its notes, its size on disk and its newest commit. Removing a vault stops serving it and leaves its data on disk. A config without a `vaults:` list serves one vault and cannot gain vaults until you list them in the file ([config keys](#configuration)). Legacy `callers` stay bound to the vault named `default` only; a new vault is never granted to them, and a config with `callers` needs a vault named `default`.

**Backups.** `obs-cli admin backup --vault default` downloads a git bundle of every ref of that vault (`obs-srv-default-YYYY-MM-DD.bundle` in the current directory, or `-o FILE`), and `obs-cli admin archive --vault default` a tar.gz of its directory, including the files git does not track (`inbox/`, `generated/`). Both are consistent: the server takes the vault's write lock, writes the snapshot to a temporary file, releases the lock and then sends the file, so a slow download never blocks writers. Together they are a complete backup; copy them off the machine. Each successful call is logged, counted (`obs_admin_requests_total{op="backup"}`, `op="archive"`) and audited: it adds an empty commit `vault.backup <vault>` or `vault.archive <vault>` to the config history (author the admin key, with the source address), so it shows in `obs-cli admin audit`; if that record cannot be written the call fails before any data is sent. An admin credential can read every vault through these two calls, so treat it like the keys it can create. At most two backups or archives run per vault at once (a third gets 429), and a download that stalls for 30 seconds is dropped.

**Import.** `obs-cli admin import --vault NAME DIR` uploads a vault directory (hidden entries and `.git` included) into a vault that exists and is empty; `--force` replaces a vault that has content. The upload is extracted with strict checks: regular files and directories only; no absolute paths or `..`; no links of any kind; no duplicate paths; no `.git` component anywhere but at the very top, in any spelling git might read as one (`.GIT`, `git~1`, a trailing dot, invisible characters), because a repository nested in the vault is a way to make git run a program named in its config, so `obs-cli admin import` refuses such a directory before uploading and the server refuses it again; paths at most 64 directories deep; and caps on entries (the directories the extraction creates count) and bytes (`OBS_IMPORT_MAX_FILES`, `OBS_IMPORT_MAX_BYTES`; the compressed upload is capped too), extracted into a staging directory beside the vault on the same volume. One import runs at a time per server (a second gets 409), and an upload that makes no progress for a minute is dropped. A top-level `.git` keeps its history and objects but its config, hooks and alternates are dropped (they can name programs to run); only how the repository is stored (`core.repositoryformatversion`, `extensions.objectformat`, `extensions.refstorage`) is carried over, so sha256 and reftable repositories stay readable (any other repository extension, such as a partial clone, is refused with 400), and stale `*.lock` files are removed. Everything git runs for the server also has `core.fsmonitor`, submodule recursion and hooks switched off. After the swap the repository is probed (HEAD resolves, status runs) and the old vault is put back if it does not work. A vault is empty for `import` without `--force` only if it has no commit or only the server's own initial one: a vault whose notes were all deleted still has history and counts as content. The server then stops serving that vault (the others keep serving), swaps the directory in, creates the git repository and index if the upload has none, and serves it again. Any failure leaves the old vault intact and serving, and a swap interrupted by a crash is repaired at the next start. With `--force` the previous content is kept as `.NAME.replaced-<time>` next to the vault on the server and the command prints that path. The import needs a vault directory under the data directory, so the config must list `vaults:` (a config without them serves the data directory itself and refuses). Imports are logged and counted (`op="import"`) and never enter the config history.

The config directory (`deploy/compose/config`) is a git repository the first admin change creates: one commit per change, authored by the admin key's or account's name, with the operation, the target and the source address in the message, never a key, password, token or hash (the diffs hold the config file, so they do hold the bcrypt and SHA-256 hashes: the directory is private to its owner). `obs-cli admin audit` reads it, and `git log -p` in that directory shows the diffs; restore an older file with `git checkout`. Failed attempts are only logged and counted (`obs_admin_requests_total`, `obs_admin_auth_failures_total`). Three failed attempts from one address in a minute (a wrong key or token, or a wrong login) block that address for five minutes: a failed attempt then gets 429, while a valid admin key or session always passes, and a login is refused without looking at the password. For admin keys this limit is not a defence against guessing (they are 256-bit generated secrets); for account passwords it is. Residual risk: any local program (all of 127.0.0.0/8 and `::1` count as one address), or a web page that fires requests at the port, can trigger the block and so lock logins out for five minutes; admin keys and existing sessions keep working, as does `obs-srv admin-password reset` on the host. Failed password attempts are counted before the check, at most two bcrypt checks run at once, and a full limiter table counts as blocked for logins. The admin listener checks neither the `Host` nor the `Origin` header: where the port is reachable and the credentials are its protection.

On Kubernetes:

```bash
kubectl port-forward pod/obs-srv-0 6066          # keep this running in another terminal
obs-cli admin login                              # account admin and the initial password from the file, then a new password
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me   # optional: an admin key for automation
```

`OBS_ADMIN_ALLOW_PUBLISHED=true` is the only way to make `OBS_ADMIN_LISTEN` a non-loopback address (the compose file sets `0.0.0.0:6066` inside the container this way, because Docker can only publish a port that the process listens on from the container's own network). Without it a non-loopback address makes the server refuse to start, and with it the server logs a warning at startup. The risk: if that port is published on all interfaces, the admin API is exposed to the network, and the admin credentials are then its only protection: a 256-bit generated key, or an account password that only the three-failures-in-a-minute block keeps from being guessed. Publish it on a host loopback address only (`127.0.0.1:6066:6066`, as the compose file does), and keep it off Ingress and Service objects.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `error: unauthorized` / HTTP 401 | Wrong API key, or `OBS_API_KEY` holds the sha256 instead of the key, or the config hash is not the hash of that token. Re-run `gen-token`, update `token_sha256`, restart (`docker compose -f deploy/compose/docker-compose.yaml restart obs-srv`). Ten failures in a minute block failed attempts from your address for a minute; a valid key still works |
| 403 `host not allowed` / `origin not allowed` | Only happens when you set `allowed_hosts` or `allowed_origins`, and the request's `Host` or `Origin` is not listed. Add it (a `Host` entry may carry `:port`, which is ignored) or remove the list, then restart |
| `address already in use` on `docker compose up` | Port 8080 is taken. Use another port: `OBS_PORT=8090 docker compose -f deploy/compose/docker-compose.yaml up -d`, and `OBS_URL=http://127.0.0.1:8090` for the client. The same for the admin port 6066: `OBS_ADMIN_PORT=6067`, and `OBS_ADMIN_URL=http://127.0.0.1:6067` |
| `conflict: vault "..." is not empty; import with force` | `obs-cli admin import` only fills an empty vault. `--force` replaces the content and keeps the old content in a directory next to the vault on the server (the command prints where; delete it when you no longer need it) |
| `OBS_VERSION` is missing | The compose file pulls `ghcr.io/foolzzz/obs-srv:$OBS_VERSION`. Set it to a release tag (`export OBS_VERSION=vX.Y.Z`), or set `OBS_IMAGE` to a full image name |
| obs-cli exit 3 | Conflict. Re-read the file, redo the edit on the new content, retry. Never retry with the old sha |
| obs-cli exit 2, "no API key configured" | Neither `OBS_URL`/`OBS_API_KEY` nor `~/.config/obs-cli/config.yaml` is set. Run `obs-cli login` (step 5) |
| Failures under 32+ parallel clients on macOS | Docker Desktop's port forwarding drops connections; it is not obs-srv. 1 to 8 clients are fine. See [docs/deploy.md](docs/deploy.md#macos-docker-desktop) |

Logs: `docker compose -f deploy/compose/docker-compose.yaml logs obs-srv` (add `-f` to follow). Logs never contain note content or tokens.

## Backup

`obs-cli admin backup --vault NAME` downloads a git bundle of the committed history of one vault, and `obs-cli admin archive --vault NAME` a tar.gz of its directory including the `inbox/` and `generated/` files git does not track. Together they are a complete backup, and the archive alone also restores everything; copy them off the machine, one pair per vault. The config directory is separate: back up `deploy/compose/config` (Docker) or `/vault/.obs-srv` (Kubernetes), which is a git repository of the admin history. To restore, unpack and import: `git clone FILE.bundle dir` (or `mkdir dir && tar -C dir -xzf FILE.tar.gz`) and then `obs-cli admin import --vault NAME --force dir`. Details: [Deploying obs-srv](docs/deploy.md#backup-and-restore).

## Kubernetes

The manifests set no namespace. They land in the namespace you pass to `kubectl`.

From the release archive (step 1 of the quick start), edit `deploy/k8s/base/config.yaml` first: replace the placeholder hash (`obs-srv gen-token` makes the key and hash) and uncomment the `obs-srv.<namespace>.svc` names for the namespace you use. Then apply the release overlay, which runs the published image instead of a locally loaded one (the overlay in a release archive already names that release's tag; in a source checkout set its `newTag`). The ingress and storage-class overlays are built on the release overlay, so they run the published image too:

```bash
kubectl apply -k deploy/k8s/overlays/release
kubectl rollout status statefulset/obs-srv
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me      # printed once
kubectl port-forward pod/obs-srv-0 6066                        # keep running in another terminal
obs-cli admin login
obs-cli admin import --vault default ~/my-vault
obs-cli admin key add --user alice --name laptop --vault default
```

The base is a StatefulSet (`obs-srv`, one replica) with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, a ClusterIP Service on port 8080, and Secret `obs-srv-config` generated from that file. The Secret is only the seed: an init container copies it to `/vault/.obs-srv/config.yaml` the first time, and the server runs on that copy, which the admin interface edits (a Secret mount is read-only). A later change of the Secret does not touch a volume that already has a config. The base config lists one explicit vault, `default`, stored in `/vault/default`, so the config directory sits next to the vaults and never inside one; the server refuses a config file inside a vault. See [Administration](#administration) and, for an install that keeps its notes at the claim root, [Deploying obs-srv](docs/deploy.md#upgrading-an-existing-cluster). Liveness is `/healthz`. Readiness is `/readyz`. The root filesystem is read-only. `/tmp` is an emptyDir. Requests are 100m CPU and 128Mi memory. Limits are 1 CPU and 512Mi.

The base itself uses the image name `obs-srv:latest` with `imagePullPolicy: IfNotPresent`; the release overlay swaps in `ghcr.io/foolzzz/obs-srv`. To run your own build, load it onto the nodes under that name (`kind load docker-image obs-srv:latest`) or push it to a registry and set the name with kustomize `images:`. Details: [Deploying obs-srv](docs/deploy.md#image).

The claim uses the cluster's default StorageClass. With no default, apply `deploy/k8s/overlays/storage-class` after naming a class in it ([details](docs/deploy.md#storage-class)).

Any Service name works for in-cluster clients (`obs-srv`, `obs-srv.<namespace>.svc`, `obs-srv.<namespace>.svc.cluster.local`): the server does not restrict the `Host` header unless you set `allowed_hosts` ([details](docs/deploy.md#in-cluster-access)).

The ingress overlay publishes `https://notes.example.com` and terminates TLS with Secret `obs-srv-tls` (a certificate for that host; the overlay does not create it). The server accepts any `Host`, so the ingress needs no config change.

Failed authentication attempts are rate limited per client address (more than 10 in a minute blocks failed attempts from that address for a minute). A valid key is never blocked. Forwarded headers are ignored because clients can forge them, so behind an ingress every request appears to come from the ingress controller: repeated bad tokens from anyone briefly turn other bad tokens into 429, but callers with a valid key are unaffected.

```bash
kubectl kustomize deploy/k8s/overlays/ingress
kubectl apply -k deploy/k8s/overlays/ingress
```

Leave the overlay off to keep the Service inside the cluster.

Import and backups work the same as on Docker, through the port-forward: `obs-cli admin import`, `admin backup`, `admin archive`. See [Deploying obs-srv](docs/deploy.md#kubernetes).

## Configuration

The process reads environment variables. Caller tokens, host checks, and spaces come from the YAML file at `OBS_CONFIG`.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_DATA_DIR` | Data directory. A vault's directory defaults to `<dir>/<name>`; without a `vaults:` list the directory itself is the single vault `default`. The former name `OBS_VAULT_DIR` still works | `/vault` |
| `OBS_LISTEN` | Listen address | `0.0.0.0:8080` |
| `OBS_CONFIG` | YAML config path. It must be writable (the admin interface edits it) and must not lie inside a vault | `/etc/obs-srv/config.yaml` |
| `OBS_ADMIN_ALLOW_PUBLISHED` | `true` lets `OBS_ADMIN_LISTEN` be a non-loopback address (for a container whose port is published on a host loopback address only); a startup warning is logged. Anything else keeps the loopback-only refusal | `false` |
| `OBS_IMPORT_MAX_BYTES` | Most bytes one `obs-cli admin import` may extract | `2147483648` (2 GiB) |
| `OBS_IMPORT_MAX_FILES` | Most entries one import may contain | `200000` |
| `OBS_ADMIN_LISTEN` | Admin interface address: a loopback `host:port`, or `off`. Anything else is refused at startup. Compose sets `0.0.0.0:6066` (published on the host's loopback only), the StatefulSet `127.0.0.1:6066` | `off` |
| `OBS_READONLY` | Read-only: index and read APIs only. Writes return 403. Out-of-band edits are not committed | `false` |
| `OBS_SCAN_INTERVAL` | How often the vault is scanned (`time.ParseDuration`, for example `2s`) | `2s` |
| `OBS_EXTERNAL_QUIET` | How long out-of-band edits must stay unchanged before they are committed | `60s` |

| YAML key | Meaning |
| --- | --- |
| `callers` | List of `{name, token_sha256}`. At least one caller. `token_sha256` is 64 hex characters, the SHA-256 of the bearer token |
| `admins` | Admin keys, `{name, sha256, expires}`, `expires` required and at most 365 days ahead. Created only by `obs-srv admin-key gen`; never write them by hand |
| `admin_accounts` | Admin logins, `{name, password_bcrypt, must_change_password}`. On a fresh config (no `admins` and no `admin_accounts` key) the server creates `admin` with a random initial password written to `initial-admin-password` next to the config file (must change; the file is deleted when the password changes). Removing the last credential by hand: leave `admin_accounts: []` / `admins: []` in the file, or the next start creates the initial account again (`obs-srv admin-key revoke` leaves `admins: []` itself); `obs-cli admin passwd` and `obs-srv admin-password reset` change them. Never write them by hand |
| `allowed_hosts` | Optional hardening. `Host` header allow-list; each entry is a host or `host:port`. Absent or empty: any `Host` is accepted. Every data endpoint needs an API key, and the unauthenticated endpoints (`/healthz`, `/readyz`) reveal nothing |
| `allowed_origins` | Optional hardening. `Origin` header allow-list. Absent or empty: any `Origin` is accepted. When set, a request that sends any other `Origin` is rejected |
| `spaces` | Optional space rules: path prefix, write policy, whether the space is in the default search. Omit to use the built-in spaces. Every entry needs a `prefix` (`""` for the root space). The vault list used to be called `spaces:` and these rules `zones:`; the server refuses a config that still uses those names |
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
| `OBS_VERSION` | Release tag of the image `ghcr.io/foolzzz/obs-srv` that compose pulls (required unless `OBS_IMAGE` is set) | none |
| `OBS_IMAGE` | A full image name; overrides `OBS_VERSION` | `ghcr.io/foolzzz/obs-srv:$OBS_VERSION` |

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. `/metrics` is Prometheus text, served on its own listener (`OBS_METRICS_LISTEN`, default `off`; compose sets `127.0.0.1:9464` inside the container, the StatefulSet `0.0.0.0:9464`), not on the API port. `/readyz` answers 503 without naming the vault that is not ready; the reason is in the log.

The image runs `git config --system --add safe.directory /vault` so git accepts `/vault` when its owner is not the process uid. The named volume is chowned to uid 10001, which is the process uid. If you change `OBS_DATA_DIR`, mark the new path safe as well.

## Build from source

Developers build with `make` from a clone (Go 1.25 or newer): `make all` runs `fmt-check`, `vet`, `lint` (`staticcheck`), `test` (`go test -race ./...`) and `build` (both binaries under `bin/`). Other targets: `dist` (release archives, `make dist VERSION=vX.Y.Z`), `docker` (image `obs-srv:local`, or `OBS_IMAGE`), `compose-up` and `compose-down` (the release compose file plus `deploy/compose/docker-compose.build.yaml`, which builds the image from the clone), `k8s-render` and `k8s-e2e`. Operating a deployment never needs make: the commands above are all `obs-srv`, `obs-cli`, `docker compose` and `kubectl`.

```bash
git clone https://github.com/foolzzz/obs-srv.git && cd obs-srv
make build                                    # bin/obs-srv and bin/obs-cli
go install github.com/foolzzz/obs-srv/cmd/obs-cli@latest   # or just obs-cli, into $(go env GOPATH)/bin
make compose-up                               # build the image and start the stack (config as in step 2)
```

If your Go is older than 1.25, `go install` prints `requires go >= 1.25.0; switching to go1.x` and downloads a newer toolchain automatically (needs network access; set `GOTOOLCHAIN=local` to forbid that and upgrade Go instead). The `obs-cli` inside the Docker image is a Linux binary: `docker cp` is fine on a Linux host, but it does not run on macOS.

## Further reading

- [Deploying obs-srv](docs/deploy.md): the release-only path for Docker and Kubernetes, the admin interface, import, backup and restore, upgrade, native binary.
- [Development guide](docs/dev.md): layout, contracts, tests, and the PR checklist.
- [Design document](docs/2026-11-30-obs-srv-erd.md): full design.
- [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian): where obs-srv deliberately behaves differently.

## License

MIT, see [LICENSE](LICENSE).
