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

Pick the archive for your OS and CPU on the [Releases page](https://github.com/foolzzz/obs-srv/releases): `obs-srv_<version>_<os>_<arch>.tar.gz` with `os` `linux` or `darwin` and `arch` `amd64` or `arm64`. Each archive holds `obs-srv`, `obs-cli`, this README, `LICENSE`, `skills/` and `deploy/` (the compose file, a seed example and the Kubernetes manifests). Example for macOS on Apple silicon (replace `TAG` with a release tag such as `v0.1.0`, and the platform to match your machine):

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

### 2. Start the service

```bash
export OBS_VERSION=$TAG
docker compose -f deploy/compose/docker-compose.yaml up -d
```

obs-srv keeps its configuration (vaults, spaces, users, API keys, admin credentials and the audit log) in a catalog, one SQLite file, and the vaults themselves next to it, all under `/data` in a Docker named volume (`obssrv_obs-srv-data`), not in a host directory. There is no config file to write. A new server starts with no vaults and with an admin account, which the next step uses. The API port is published on `127.0.0.1:8080` and the admin port on `127.0.0.1:6066`, both host loopback only. Check it:

```bash
curl -s http://127.0.0.1:8080/readyz        # expect: {"status":"ok"}
```

Optional seed: to carry over the config file of an earlier version, or to start with vaults and keys in place, put a YAML file at `deploy/compose/seed/config.yaml` (or in `OBS_SEED_DIR`) before the first start. It is imported once, only into a new catalog, and never read again. Check it first with `obs-srv seed check FILE`. See [`deploy/config.example.yaml`](deploy/config.example.yaml) for the format.

Stop the service with `docker compose -f deploy/compose/docker-compose.yaml down`; the volume stays. Upgrading within this version line is a new `OBS_VERSION` and `up -d` again; moving from a version that kept its settings in a config file is not in place, see [Deploying obs-srv](docs/deploy.md#upgrading-from-a-version-before-the-catalog).

### 3. Log in as admin, create a vault and a key

An admin account opens only the admin interface (vaults, spaces, users, API keys, import, backups); it cannot read a note. The first start created the account `admin` with a random password, written to a file in the volume. Read it, log in (the login asks for a new password at once), then create a vault, a user and an API key:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /data/initial-admin-password
obs-cli admin login            # account admin, that password, then a new password twice
obs-cli admin vault add default --description "General knowledge and memory"
obs-cli admin user add agent
obs-cli admin key add --user agent --name laptop --vault default      # prints the API key once; keep it
```

The API key is the one `obs-cli login` asks for in step 5; it cannot be recovered later, only replaced. The vault `default` lives in the volume at `/data/vaults/default`. A vault created this way has no spaces: the whole vault is one area (writable, in git, searched, trusted); add spaces with `obs-cli admin space add` ([Administration](#administration)).

### 4. Import your notes

Bring in an existing vault (a directory of Markdown files, with or without `.git`; hidden directories are included) and add more vaults and keys if you want them:

```bash
obs-cli admin import --vault default ~/my-vault
obs-cli admin vault add recipes --description "Recipes and menus"
obs-cli admin key add --user agent --name desktop --vault default --vault recipes   # prints the key once
obs-cli admin vault list                                                            # size, notes, head commit, readiness
```

A vault must be empty to import into it; `--force` replaces one that has content and keeps the old content in a directory next to it on the server (the command says where). To try the service with sample notes, import the `testdata/vault` directory of a clone of this repository. More on the admin commands, backups and the security model: [Administration](#administration).

### 5. Point obs-cli at the service

Run the login command. It asks for the URL and the API key (typed without echo), checks them against the server and saves them:

```bash
obs-cli login
```

It saves an entry with `url` and the key as `api_key` to `~/.config/obs-cli/config.yaml` (mode 0600); there is no separate key file. Logging in again over an entry made by an earlier version, which pointed at a `<profile>.key` file, moves the key into the config and deletes that file. Options: `--profile NAME` (entry name, default `default`), `--url URL`, and `--api-key-stdin` to read the key from stdin without any prompt (for scripts: `printf '%s' "$OBS_API_KEY" | obs-cli login --url http://127.0.0.1:8080 --api-key-stdin`). The key is never accepted as an argument and never printed. `obs-cli logout [--profile NAME]` removes an entry (and the `<profile>.key` file of an entry made by an earlier version). A command run in a terminal with nothing configured offers to start `login` for you; agents and scripts get an error instead and never a prompt.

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
    api_key: obs_...                              # what `obs-cli login` writes
  # api_key_file reads the key from a file (chmod 600) instead:
  # shared:
  #   url: http://127.0.0.1:8080
  #   api_key_file: ~/.config/obs-cli/shared.key
  # api_key_cmd runs through `sh -c` and prints the key, for example a macOS keychain item:
  # work:
  #   url: https://notes.example.com
  #   api_key_cmd: security find-generic-password -s obs-srv -w
```

Each entry takes `url` plus one of `api_key` (stored in the file as written by `obs-cli login`), `api_key_file` (the key lives in a separate file), or `api_key_cmd` (a command that prints it, so the key can stay in a keychain). The config file holds secrets: keep it mode 0600 (`login` writes it that way) and out of backups and repositories. Precedence: command-line flags, then `OBS_URL`/`OBS_API_KEY`, then the config file. `--profile NAME` selects a config entry and wins over the environment. Avoid `--api-key` (it shows in process lists).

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

Give every client its own user and API key (for example `claude-code`, `codex`, `looper`), so each one is audited and revocable separately. The examples below use `$OBS_API_KEY` for the key of that client.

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
| `obs_whoami` | The key's user, name, expiry and the vaults it can use, with each vault's description and spaces (prefix, description, rules) |

### Option 3: the REST API

A program can call the REST API directly. Every operation is `POST /v1/<op>` with a JSON body (the request and response types are in [`pkg/api`](pkg/api)), except `GET /v1/status`. It uses the same bearer key as the other options, and an `Obs-Vault` header names the vault when the key is bound to several.

### One API key per agent

Give every agent its own key. Commits then name the agent's user and key, each key is bound only to the vaults that agent needs, and one key can be revoked without touching the others. For an agent that runs unattended, also limit the spaces its key may write (see [Limiting what a key may write](#limiting-what-a-key-may-write)).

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

3. Tell each agent which entry to use with `OBS_PROFILE`, set in the environment the agent gives its shell commands. The key stays in the obs-cli config file and never appears in the agent's configuration:

   | Agent | Setting |
   | --- | --- |
   | Claude Code | `~/.claude/settings.json`: `"env": {"OBS_PROFILE": "claude-code"}` |
   | Codex | `~/.codex/config.toml`: `[shell_environment_policy]` with `set = { OBS_PROFILE = "codex" }` |
   | Other agents | Whatever sets environment variables for the agent's commands |

   `obs-cli whoami` run by the agent shows which key it uses. `--profile` on the command line still wins over `OBS_PROFILE`, and `OBS_PROFILE` wins over `OBS_URL`/`OBS_API_KEY`.

4. For MCP, put each agent's own key in its MCP entry: `--header "Authorization: Bearer <key>"` for Claude Code, and for Codex `--bearer-token-env-var` naming a variable that holds that agent's key.

Agents that run as the same operating-system user can read each other's config file and so each other's keys. Separate keys give attribution, per-agent vaults and independent revocation; they do not isolate agents that share an account.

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

Vaults, spaces, users and API keys are managed through the admin interface; they live in the catalog (see [Configuration](#configuration)), not in a file you edit. It is a second HTTP listener (`OBS_ADMIN_LISTEN`, off in the binary) on port 6066. The compose file publishes it on the host's loopback address only, `127.0.0.1:6066` (`OBS_ADMIN_PORT` changes the host port), so a plain `obs-cli admin ...` on your machine reaches it. On Kubernetes it listens on the pod's loopback and you reach it with `kubectl port-forward pod/obs-srv-0 6066`.

Two kinds of credential open only this interface (neither can read notes through the main API, and an API key cannot open it; but `obs-cli admin backup` and `archive` hand an admin every vault's full content, and each such read is audited): an **admin account** (a name and a password, for people at a terminal) and an **admin key** (for automation). A fresh server has the account `admin` with a random initial password that you read from a file, and the first login forces a new password. The admin interface cannot create or read credentials, apart from the login and password-change calls below.

**First login (initial account).** There is no default password. On the first start with the admin listener on, if the catalog has no admin key and no admin account and never had one, the server creates the account `admin` with a random password that must be changed at the first login. Only the bcrypt hash goes into the catalog. The plaintext is written to `<data dir>/initial-admin-password` (mode 0600; the log names only the path), and the file is deleted when the account's password is changed (`obs-cli admin passwd` or `obs-srv admin-password reset`). Revoking every credential later does not bring the initial account back. Read the file where the server runs:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /data/initial-admin-password
kubectl exec obs-srv-0 -- cat /data/initial-admin-password        # Kubernetes
```

then:

```bash
obs-cli admin login      # asks for the account (default admin) and the password, then for a new password twice
```

The new password needs at least 12 characters and must differ from the old (initial) one; it is stored as a bcrypt hash (cost 12). A session token (`obsadm_...`, 12 hours, kept only in the server's memory and lost on a restart) is saved as `api_key` in the `admin:` section of `~/.config/obs-cli/config.yaml` (mode 0600; an `api_key_file` entry from an earlier version still works, and `admin login` or `admin logout` deletes the `.admin.key` it pointed at); when it runs out, `obs-cli admin ...` offers to log in again on a terminal, and exits 2 with a hint elsewhere. While an account must still change its password, its sessions can call only `whoami` and `passwd` (everything else answers 403 `password_change_required`).

```bash
obs-cli admin passwd                         # old password, then the new one twice; ends the account's other sessions
printf '%s\n' "$PW" | obs-cli admin login --url http://127.0.0.1:6066 --password-stdin [--name admin]   # scripts
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-password reset --name admin   # lost password
```

`obs-srv admin-password reset --name NAME [--data-dir DIR] [--stdin]` is a local command: it runs in the container or pod, as the server's user (it refuses to run as another owner of the catalog files). It reads the new password twice from the terminal (or one line from stdin with `--stdin`), applies the same rules, creates the account if it is missing, clears `must_change_password`, and a running server applies it within a few seconds and ends that account's sessions.

**Admin keys** stay available for automation. The key is shown once and expires in 90 days unless you choose another time (`--expires 30d` or `--expires 2027-03-01`, at most 365 days); the catalog stores only its SHA-256. Create it with a local command inside the container:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key gen --name me [--expires 90d|YYYY-MM-DD]
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key revoke --name me
```

Both take `[--data-dir DIR]` and refuse to run as another owner of the catalog files: never use `sudo` on the host, because a root-owned `-wal` file would stop the server from writing the catalog. The server applies the change within a few seconds. Then save the key (checked against the server first, stored with mode 0600):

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

The commands are `login`, `logout`, `passwd`, `whoami`, `vault add|update|remove|list`, `space list|add|update|remove`, `user add|disable|enable|list`, `key add|bind|unbind|scope|revoke|list`, `audit`, `import`, `backup`, `archive` and `catalog-backup` (`obs-cli admin help`). Each change is one SQLite transaction together with its audit row. What can fail (creating a vault directory, `git init`, building the index) is prepared before the commit and the new state goes live only after it, so a failure changes nothing. Changes made by a local command (another process) reach the running server within about a second. `vault list` shows, per vault, whether it is ready, its notes, its size on disk and its newest commit. Removing a vault removes it and its spaces from the catalog and stops serving it; its data stays on disk, and the audit entry keeps the removed definition. Zero vaults are allowed. Users that came from `callers` in an old seed are ordinary users.

**Spaces.** A vault created with `obs-cli admin vault add` has no spaces: the whole vault is one area (writable, in git, searched, trusted). A space is a partition of a vault by path prefix with its own rules. Add and change them at runtime:

```bash
obs-cli admin space list --vault default
obs-cli admin space add --vault default notes --prefix notes/ [--write allow|flag|registered|deny] [--flag F] \
    [--registered DIR]... [--git=false] [--search-default=false] [--untrusted] [--description D] \
    [--commit-prefix P] [--required-field F]... [--stale-days N]
obs-cli admin space update --vault default notes --write deny      # only the flags you give change
obs-cli admin space remove --vault default notes                   # notes stay; they fall to the remaining spaces
```

A space change applies at once and reindexes only that vault. `whoami` and the MCP connection instructions list each bound vault's spaces with prefix, description and rules. The four-space layout of earlier versions (codex-mem, mine, inbox, generated) is now only an example, in [`deploy/config.example.yaml`](deploy/config.example.yaml).

**Limiting what a key may write.** By default a key may write every space of the vaults it is bound to, within the space rules. A key can instead carry a write scope per vault: the spaces it may write there. The server enforces it for REST and MCP alike, so an unattended agent's key can be limited to one space without trusting the client.

```bash
obs-cli admin key scope --user bot --name main --vault default --write notes [--write other]...   # only these spaces
obs-cli admin key scope --user bot --name main --vault default --read-only                        # no writes in this vault
obs-cli admin key scope --user bot --name main --vault default --any                              # lift the limit
obs-cli admin key add --user bot --name main --vault default --write notes                        # limited from the start
```

Space names are those of `admin space list`; `root` names the part of the vault outside every prefix (unless a space with an empty prefix replaces it). `key list` and `whoami` show the scope per vault, and a change applies to the next request, including in an open MCP session. A write outside the scope is answered 403 (`this key may not write space "root"; it may write: notes`), the whole batch is rejected and nothing is written, and `obs_srv_denied_total{reason="key_scope"}` counts it. Details:

- Space rules still apply on top: a scope that includes a `flag` space still needs its flag, and a `deny` space stays closed.
- `mv` needs both ends inside the scope. Links that a move rewrites in notes outside the scope are still rewritten, as the space rules allow today.
- A key without a scope is unrestricted, so existing keys behave as before. An empty scope is read-only.
- `key unbind` drops the vault's scope, so binding the vault again is unrestricted. Removing a space does not edit scopes: a scope naming a space that no longer exists matches nothing (it fails closed).

**Backups.** `obs-cli admin backup --vault default` downloads a git bundle of every ref of that vault (`obs-srv-default-YYYY-MM-DD.bundle` in the current directory, or `-o FILE`), and `obs-cli admin archive --vault default` a tar.gz of its directory, including the files git does not track (for example an untracked `inbox/`). Both are consistent: the server takes the vault's write lock, writes the snapshot to a temporary file, releases the lock and then sends the file, so a slow download never blocks writers. Together they are a complete backup of the vault data; copy them off the machine. Each successful call is logged, counted (`obs_admin_requests_total{op="backup"}`, `op="archive"`) and audited (`vault.backup`, `vault.archive`, with the source address); if that record cannot be written the call fails before any data is sent. An admin credential can read every vault through these two calls, so treat it like the keys it can create. At most two backups or archives run per vault at once (a third gets 429), and a download that stalls for 30 seconds is dropped.

`obs-cli admin catalog-backup [-o FILE]` downloads a consistent copy of the catalog (SQLite `VACUUM INTO`, a SQLite file; audited as `catalog.backup`). It holds the key and password hashes, so keep it as a secret. Back up both the catalog and every vault: the catalog does not contain notes, the vault backups do not contain users or keys. Restore: [Deploying obs-srv](docs/deploy.md#restoring-the-catalog).

**Import.** `obs-cli admin import --vault NAME DIR` uploads a vault directory (hidden entries and `.git` included) into a vault that exists and is empty; `--force` replaces a vault that has content. The upload is extracted with strict checks: regular files and directories only; no absolute paths or `..`; no links of any kind; no duplicate paths; no `.git` component anywhere but at the very top, in any spelling git might read as one (`.GIT`, `git~1`, a trailing dot, invisible characters), because a repository nested in the vault is a way to make git run a program named in its config, so `obs-cli admin import` refuses such a directory before uploading and the server refuses it again; paths at most 64 directories deep; and caps on entries (the directories the extraction creates count) and bytes (`OBS_IMPORT_MAX_FILES`, `OBS_IMPORT_MAX_BYTES`; the compressed upload is capped too), extracted into a staging directory beside the vault on the same volume. One import runs at a time per server (a second gets 409), and an upload that makes no progress for a minute is dropped. A top-level `.git` keeps its history and objects but its config, hooks and alternates are dropped (they can name programs to run); only how the repository is stored (`core.repositoryformatversion`, `extensions.objectformat`, `extensions.refstorage`) is carried over, so sha256 and reftable repositories stay readable (any other repository extension, such as a partial clone, is refused with 400), and stale `*.lock` files are removed. Everything git runs for the server also has `core.fsmonitor`, submodule recursion and hooks switched off. After the swap the repository is probed (HEAD resolves, status runs) and the old vault is put back if it does not work. A vault is empty for `import` without `--force` only if it has no commit or only the server's own initial one: a vault whose notes were all deleted still has history and counts as content. The server then stops serving that vault (the others keep serving), swaps the directory in, creates the git repository and index if the upload has none, and serves it again. Any failure leaves the old vault intact and serving, and a swap interrupted by a crash is repaired at the next start. With `--force` the previous content is kept as `.NAME.replaced-<time>` next to the vault on the server and the command prints that path. Imports are logged, counted (`op="import"`) and audited (`vault.import`).

**Audit log.** `obs-cli admin audit [--limit N] [--before ID]` reads the audit table of the catalog. Entries have an id and an optional JSON detail. Every successful catalog change is audited, whether it came from the admin API, a local command or the seed import, and so are logins (`admin.login`), password changes (`admin.passwd`, `admin-password.reset`), the initial account (`admin-account.initial`), `vault.backup`, `vault.archive`, `vault.import` and `catalog.backup`. No key, hash or password appears in the audit log or in the logs. Failed attempts (bad credentials, refused changes) are only logged and counted (`obs_admin_requests_total`, `obs_admin_auth_failures_total`). Three failed attempts from one address in a minute (a wrong key or token, or a wrong login) block that address for five minutes: a failed attempt then gets 429, while a valid admin key or session always passes, and a login is refused without looking at the password. For admin keys this limit is not a defence against guessing (they are 256-bit generated secrets); for account passwords it is. Residual risk: any local program (all of 127.0.0.0/8 and `::1` count as one address), or a web page that fires requests at the port, can trigger the block and so lock logins out for five minutes; admin keys and existing sessions keep working, as does `obs-srv admin-password reset` in the container. Failed password attempts are counted before the check, at most two bcrypt checks run at once, and a full limiter table counts as blocked for logins. The admin listener checks neither the `Host` nor the `Origin` header: where the port is reachable and the credentials are its protection.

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
| `error: unauthorized` / HTTP 401 | Wrong API key, or `OBS_API_KEY` holds the sha256 instead of the key, or the key was revoked or has expired (`obs-cli admin key list`). Make a new one with `obs-cli admin key add`. Ten failures in a minute block failed attempts from your address for a minute; a valid key still works |
| 403 `host not allowed` / `origin not allowed` | Only happens when you set `OBS_ALLOWED_HOSTS` or `OBS_ALLOWED_ORIGINS`, and the request's `Host` or `Origin` is not listed. Add it (a `Host` entry may carry `:port`, which is ignored) or unset the variable, then restart |
| The server exits at start with a seed error | The seed file (`OBS_SEED`) is invalid, and a bad seed never starts an empty server. Fix it, check it with `obs-srv seed check FILE`, and start again. After the first successful start the seed is not read any more |
| `address already in use` on `docker compose up` | Port 8080 is taken. Use another port: `OBS_PORT=8090 docker compose -f deploy/compose/docker-compose.yaml up -d`, and `OBS_URL=http://127.0.0.1:8090` for the client. The same for the admin port 6066: `OBS_ADMIN_PORT=6067`, and `OBS_ADMIN_URL=http://127.0.0.1:6067` |
| `conflict: vault "..." is not empty; import with force` | `obs-cli admin import` only fills an empty vault. `--force` replaces the content and keeps the old content in a directory next to the vault on the server (the command prints where; delete it when you no longer need it) |
| `OBS_VERSION` is missing | The compose file pulls `ghcr.io/foolzzz/obs-srv:$OBS_VERSION`. Set it to a release tag (`export OBS_VERSION=vX.Y.Z`), or set `OBS_IMAGE` to a full image name |
| obs-cli exit 3 | Conflict. Re-read the file, redo the edit on the new content, retry. Never retry with the old sha |
| obs-cli exit 2, "no API key configured" | Neither `OBS_URL`/`OBS_API_KEY` nor `~/.config/obs-cli/config.yaml` is set. Run `obs-cli login` (step 5) |
| Failures under 32+ parallel clients on macOS | Docker Desktop's port forwarding drops connections; it is not obs-srv. 1 to 8 clients are fine. See [docs/deploy.md](docs/deploy.md#macos-docker-desktop) |

Logs: `docker compose -f deploy/compose/docker-compose.yaml logs obs-srv` (add `-f` to follow). Logs never contain note content or tokens.

## Backup

`obs-cli admin backup --vault NAME` downloads a git bundle of the committed history of one vault, and `obs-cli admin archive --vault NAME` a tar.gz of its directory including the files git does not track (for example an untracked `inbox/`). Together they are a complete backup of the vault data, and the archive alone also restores everything; copy them off the machine, one pair per vault. The catalog (users, keys, spaces, admin credentials, audit log) is separate: `obs-cli admin catalog-backup -o FILE` downloads a consistent copy. Back up both. To restore a vault, unpack and import: `git clone FILE.bundle dir` (or `mkdir dir && tar -C dir -xzf FILE.tar.gz`) and then `obs-cli admin import --vault NAME --force dir`. To restore the catalog, stop the server, put the file at `<data dir>/obs-srv.db` (mode 0600, owned by the server user), delete `obs-srv.db-wal` and `obs-srv.db-shm`, and start. Details: [Deploying obs-srv](docs/deploy.md#backup-and-restore).

## Kubernetes

The manifests set no namespace. They land in the namespace you pass to `kubectl`.

From the release archive (step 1 of the quick start), edit `deploy/k8s/base/config.yaml` only if you want a different seed (it creates the vault `default` with no spaces and no keys; the Secret is imported once, see below). Then apply the release overlay, which runs the published image instead of a locally loaded one (the overlay in a release archive already names that release's tag; in a source checkout set its `newTag`). The ingress and storage-class overlays are built on the release overlay, so they run the published image too:

```bash
kubectl apply -k deploy/k8s/overlays/release
kubectl rollout status statefulset/obs-srv
kubectl exec obs-srv-0 -- cat /data/initial-admin-password     # the initial admin password
kubectl port-forward pod/obs-srv-0 6066                        # keep running in another terminal
obs-cli admin login                                            # account admin, that password, then a new password twice
obs-cli admin user add alice
obs-cli admin key add --user alice --name laptop --vault default
obs-cli admin import --vault default ~/my-vault
```

The base is a StatefulSet (`obs-srv`, one replica) with a 1Gi `ReadWriteOnce` volume mounted at `/data` (claim template `data`, so the claim is `data-obs-srv-0`), a ClusterIP Service on port 8080, and Secret `obs-srv-config` generated from `deploy/k8s/base/config.yaml`. The volume holds the catalog `/data/obs-srv.db` and the vaults in `/data/vaults/<name>`; use block storage (not NFS: the catalog uses SQLite WAL). The Secret is mounted read-only at `/etc/obs-srv` (optional) and is only the seed: the server imports it once, on the first start with an empty catalog. A later change of the Secret has no effect (the server logs a notice). The base seed has one vault, `default`, with `spaces: []` and no keys. See [Administration](#administration) and, for an install from a version that kept a config file, [Deploying obs-srv](docs/deploy.md#upgrading-an-existing-cluster). Liveness is `/healthz`. Readiness is `/readyz`. The root filesystem is read-only. `/tmp` is an emptyDir. Requests are 100m CPU and 128Mi memory. Limits are 1 CPU and 512Mi.

The base itself uses the image name `obs-srv:latest` with `imagePullPolicy: IfNotPresent`; the release overlay swaps in `ghcr.io/foolzzz/obs-srv`. To run your own build, load it onto the nodes under that name (`kind load docker-image obs-srv:latest`) or push it to a registry and set the name with kustomize `images:`. Details: [Deploying obs-srv](docs/deploy.md#image).

The claim uses the cluster's default StorageClass. With no default, apply `deploy/k8s/overlays/storage-class` after naming a class in it ([details](docs/deploy.md#storage-class)).

Any Service name works for in-cluster clients (`obs-srv`, `obs-srv.<namespace>.svc`, `obs-srv.<namespace>.svc.cluster.local`): the server does not restrict the `Host` header unless you set `OBS_ALLOWED_HOSTS` ([details](docs/deploy.md#in-cluster-access)).

The ingress overlay publishes `https://notes.example.com` and terminates TLS with Secret `obs-srv-tls` (a certificate for that host; the overlay does not create it). The server accepts any `Host`, so the ingress needs no config change.

Failed authentication attempts are rate limited per client address (more than 10 in a minute blocks failed attempts from that address for a minute). A valid key is never blocked. Forwarded headers are ignored because clients can forge them, so behind an ingress every request appears to come from the ingress controller: repeated bad tokens from anyone briefly turn other bad tokens into 429, but callers with a valid key are unaffected.

```bash
kubectl kustomize deploy/k8s/overlays/ingress
kubectl apply -k deploy/k8s/overlays/ingress
```

Leave the overlay off to keep the Service inside the cluster.

Import and backups work the same as on Docker, through the port-forward: `obs-cli admin import`, `admin backup`, `admin archive`. See [Deploying obs-srv](docs/deploy.md#kubernetes).

## Configuration

Runtime configuration is the catalog, a SQLite file `<data dir>/obs-srv.db` (mode 0600, with SQLite WAL files `obs-srv.db-wal` and `-shm` and an open lock `obs-srv.db.lock` next to it). It holds the vaults and their spaces, users, API keys (SHA-256 only), admin keys (SHA-256), admin accounts (bcrypt) and the audit log, and is changed with `obs-cli admin` (see [Administration](#administration)); design: [Runtime configuration: SQLite catalog](docs/2026-12-01-catalog.md). There is no config file, no config history and no reload signal. The data directory must be on a local filesystem, not NFS (WAL). Vaults live in `<data dir>/vaults/<name>` by default; a vault directory may not be the data directory or contain it, and vault directories may not nest.

The process reads environment variables (process settings; changing one needs a restart):

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_DATA_DIR` | Data directory: the catalog and the vaults. The former name `OBS_VAULT_DIR` still works | `/data` |
| `OBS_LISTEN` | Listen address | `0.0.0.0:8080` |
| `OBS_SEED` | Seed file (YAML), imported once into an empty catalog on the first start. If unset, `OBS_CONFIG` is used, then `/etc/obs-srv/config.yaml` | `/etc/obs-srv/config.yaml` |
| `OBS_ADMIN_ALLOW_PUBLISHED` | `true` lets `OBS_ADMIN_LISTEN` be a non-loopback address (for a container whose port is published on a host loopback address only); a startup warning is logged. Anything else keeps the loopback-only refusal | `false` |
| `OBS_IMPORT_MAX_BYTES` | Most bytes one `obs-cli admin import` may extract | `2147483648` (2 GiB) |
| `OBS_IMPORT_MAX_FILES` | Most entries one import may contain | `200000` |
| `OBS_ADMIN_LISTEN` | Admin interface address: a loopback `host:port`, or `off`. Anything else is refused at startup. Compose sets `0.0.0.0:6066` (published on the host's loopback only), the StatefulSet `127.0.0.1:6066` | `off` |
| `OBS_METRICS_LISTEN` | Prometheus `/metrics` listener, or `off` | `off` |
| `OBS_READONLY` | Read-only: index and read APIs only. Writes return 403. Out-of-band edits are not committed | `false` |
| `OBS_SCAN_INTERVAL` | How often the vault is scanned (`time.ParseDuration`, for example `2s`) | `2s` |
| `OBS_EXTERNAL_QUIET` | How long out-of-band edits must stay unchanged before they are committed | `60s` |
| `OBS_ALLOWED_HOSTS` | Optional hardening. Comma-separated `Host` allow-list; each entry is a host or `host:port`. Unset or empty: any `Host` is accepted. Every data endpoint needs an API key, and the unauthenticated endpoints (`/healthz`, `/readyz`) reveal nothing | none |
| `OBS_ALLOWED_ORIGINS` | Optional hardening. Comma-separated `Origin` allow-list. Unset or empty: any `Origin` is accepted. When set, a request that sends any other `Origin` is rejected | none |
| `OBS_MAX_READ_BYTES` | Cap on a single read response | `262144` (256 KiB) |
| `OBS_EXTERNAL_AUTHOR` | Git author for commits of out-of-band edits | `external` |
| `OBS_TZ` | Time zone | the process's local zone |

These settings used to be YAML keys (`allowed_hosts`, `allowed_origins`, `max_read_bytes`, `external_author`, `timezone`).

**Seed.** A YAML file (the format of the old config file: `vaults` with per-vault `spaces`, top-level `spaces`, `users` with keys bound under `vaults:`, `callers`, `admins`, `admin_accounts`) is imported once, in one transaction, only into a new catalog (empty, never seeded, empty audit log), by the server on its first start. The seed's vaults are prepared before the import commits; if one cannot be created or served, nothing is written and the catalog stays new for a corrected seed. A local `obs-srv` command refuses to run on a new catalog while a seed is waiting. A catalog that was seeded or used never takes a seed again, even if it was emptied later. Afterwards it is never read; if it changes, the server logs a notice. Unknown keys and the old names (`zones:`, a vault list under `spaces:`, keys bound under `spaces:`) are refused, and a seed with any error makes the server refuse to start (it never starts empty in its place). The seed's process settings (`allowed_hosts`, `allowed_origins`, `max_read_bytes`, `external_author`, `timezone`) are not imported: the server logs a warning for each one that is set in the seed but not in the environment, and `obs-srv seed check FILE` prints them. `obs-srv seed check FILE` validates a seed with every rule (against `OBS_DATA_DIR`), including that each vault directory can be created, without writing anything.

- A seed without `vaults:` creates one vault `default` in `<data dir>/vaults/default`. `callers` become ordinary users (one key of the same name, bound to `default`).
- A vault without its own `spaces` gets the top-level `spaces:`. If the seed has no `spaces:` key at all, each vault gets the four spaces of earlier versions (`codex-mem`, `mine` with the flag `allow_mine`, `inbox` untrusted, not in git and not searched by default, `generated` writable only under registered directories); an explicit `spaces: []` means none.
- If the seed file sits in the old config directory's git repository, that history (the earlier admin audit) is imported as audit rows.

Vaults created later with `obs-cli admin vault add` have no spaces.

The client reads `OBS_URL` (service base URL) and `OBS_API_KEY` (the API key, not the hash).

Compose interpolates these. Only `OBS_READONLY` and `OBS_TZ` are passed into the process from your shell (the compose file sets the data directory, seed and listener variables itself). The data is the named volume `obs-srv-data` (Docker name `obssrv_obs-srv-data`), mounted at `/data`, not a host path.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_PORT` | Loopback port on the host | `8080` |
| `OBS_ADMIN_PORT` | Loopback port on the host for the admin interface (use it as `OBS_ADMIN_URL=http://127.0.0.1:<port>`) | `6066` |
| `OBS_READONLY` | Passed through to the process | `false` |
| `OBS_SEED_DIR` | Optional host directory mounted read-only at `/etc/obs-srv`; its `config.yaml` is the seed (`OBS_SEED=/etc/obs-srv/config.yaml`) | `deploy/compose/seed` |
| `OBS_VERSION` | Release tag of the image `ghcr.io/foolzzz/obs-srv` that compose pulls (required unless `OBS_IMAGE` is set) | none |
| `OBS_IMAGE` | A full image name; overrides `OBS_VERSION` | `ghcr.io/foolzzz/obs-srv:$OBS_VERSION` |

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. `/metrics` is Prometheus text, served on its own listener (`OBS_METRICS_LISTEN`, default `off`; compose sets `127.0.0.1:9464` inside the container, the StatefulSet `0.0.0.0:9464`), not on the API port. Search metric: `obs_srv_search_total{op,caller,outcome}` counts successful `search` and `grep` calls (REST and MCP) as `hit` or `empty`; errors are not counted. For these calls the request log line also carries `results` (the number of matches) and `query` (the query or pattern as sent), so search queries appear in the request log. Catalog metrics: `obs_catalog_changes_total{op,result}` (`result` is `ok`, `invalid`, `not_found`, `conflict`, `apply_error` or `error`) and `obs_catalog_refresh_total{result}` (changes by other processes picked up by the server); alert when `obs_catalog_refresh_total{result="error"}` keeps rising for more than a minute. `/readyz` answers 503 without naming the vault that is not ready; the reason is in the log.

The image runs as uid 10001, which owns `/data` (mode 0700); git's `safe.directory` is set for every path in the image, so vault directories need no extra setup.

## Build from source

Developers build with `make` from a clone (Go 1.25 or newer): `make all` runs `fmt-check`, `vet`, `lint` (`staticcheck`), `test` (`go test -race ./...`) and `build` (both binaries under `bin/`). Other targets: `dist` (release archives, `make dist VERSION=vX.Y.Z`), `docker` (image `obs-srv:local`, or `OBS_IMAGE`), `compose-up` and `compose-down` (the release compose file plus `deploy/compose/docker-compose.build.yaml`, which builds the image from the clone), `k8s-render` and `k8s-e2e`. Operating a deployment never needs make: the commands above are all `obs-srv`, `obs-cli`, `docker compose` and `kubectl`.

```bash
git clone https://github.com/foolzzz/obs-srv.git && cd obs-srv
make build                                    # bin/obs-srv and bin/obs-cli
go install github.com/foolzzz/obs-srv/cmd/obs-cli@latest   # or just obs-cli, into $(go env GOPATH)/bin
make compose-up                               # build the image and start the stack (then steps 2 and 3)
```

If your Go is older than 1.25, `go install` prints `requires go >= 1.25.0; switching to go1.x` and downloads a newer toolchain automatically (needs network access; set `GOTOOLCHAIN=local` to forbid that and upgrade Go instead). The `obs-cli` inside the Docker image is a Linux binary: `docker cp` is fine on a Linux host, but it does not run on macOS.

## Further reading

- [Deploying obs-srv](docs/deploy.md): the release-only path for Docker and Kubernetes, the admin interface, import, backup and restore (vaults and the catalog), upgrade, native binary.
- [Development guide](docs/dev.md): layout, contracts, tests, and the PR checklist.
- [Design document](docs/2026-11-30-obs-srv-erd.md): full design.
- [Runtime configuration: SQLite catalog](docs/2026-12-01-catalog.md): the catalog, the seed, local commands, upgrading.
- [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian): where obs-srv deliberately behaves differently.

## License

MIT, see [LICENSE](LICENSE).
