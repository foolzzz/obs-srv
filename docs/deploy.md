# Deploying obs-srv

obs-srv owns its data. The catalog (one SQLite file) and the vaults live in one data directory, `/data` in the container, which is not shared with Obsidian or any other program. Locally it is a Docker named volume. On Kubernetes it is the PersistentVolumeClaim the StatefulSet creates. A native binary uses a directory you choose (`OBS_DATA_DIR`), which is not isolated.

Copy backups (vault bundles and archives, and the catalog backup) off the machine that runs the service. A disk failure there takes the volume with it.

## The data directory

```
<data dir>/obs-srv.db                 the catalog (0600), with obs-srv.db-wal, obs-srv.db-shm and an open lock obs-srv.db.lock beside it
<data dir>/initial-admin-password     only until the initial admin password is changed (0600)
<data dir>/vaults/<name>/             one directory per vault, each its own git repository
```

The catalog holds the vaults and their spaces, users, API keys (SHA-256 only), admin keys (SHA-256), admin accounts (bcrypt) and the audit log. There is no config file, no config git history and no reload signal: `obs-cli admin` changes the catalog, one SQLite transaction per operation together with its audit row. Changes made by a local `obs-srv` command (another process) are picked up by the running server within about a second. A vault directory may not be the data directory or contain it, and vault directories may not nest. The data directory must be on a local filesystem (WAL), not NFS. The design is in [Runtime configuration: SQLite catalog](2026-12-01-catalog.md).

Process settings are environment variables and need a restart: `OBS_DATA_DIR` (`/data`; `OBS_VAULT_DIR` is accepted as the old name), `OBS_LISTEN`, `OBS_ADMIN_LISTEN`, `OBS_ADMIN_ALLOW_PUBLISHED`, `OBS_METRICS_LISTEN`, `OBS_READONLY`, `OBS_SCAN_INTERVAL`, `OBS_EXTERNAL_QUIET`, `OBS_IMPORT_MAX_BYTES`, `OBS_IMPORT_MAX_FILES`, `OBS_SEED`, `OBS_ALLOWED_HOSTS`, `OBS_ALLOWED_ORIGINS`, `OBS_MAX_READ_BYTES`, `OBS_EXTERNAL_AUTHOR` and `OBS_TZ`; the README lists them with their defaults.

**Seed.** A YAML file in the format of the old config file is imported once, in one transaction, only into a new catalog (empty, never seeded, empty audit log), by the server on its first start. The seed's vaults are prepared before the import commits; if one cannot be created or served, nothing is written and the catalog stays new for a corrected seed. A local `obs-srv` command refuses to run on a new catalog while a seed is waiting. A catalog that was seeded or used never takes a seed again, even if it was emptied later. `OBS_SEED` names it; if unset, `OBS_CONFIG`, then `/etc/obs-srv/config.yaml`. Afterwards it is never read; if it changes the server logs a notice. A seed with any error (unknown keys and the old names `zones:`, a vault list under `spaces:` or keys bound under `spaces:` count) makes the server refuse to start; it never starts empty in its place. The seed's process settings (`allowed_hosts`, `allowed_origins`, `max_read_bytes`, `external_author`, `timezone`) are not imported: the server logs a warning for each one that is set in the seed but not in the environment. `obs-srv seed check FILE` validates a seed with every rule (against `OBS_DATA_DIR`; point it at a scratch directory when you run it on the host), including that each vault directory can be created, without writing anything, and prints those settings. A seed without `vaults:` creates one vault `default`; `callers` become ordinary users with one key bound to `default`; a seed with no `spaces:` key gives each vault without its own spaces the four spaces of earlier versions (`spaces: []` means none). Without any seed, a new server has no vaults and the initial admin account. Vaults created later with `obs-cli admin vault add` have no spaces: the whole vault is one area (writable, in git, searched, trusted). [`deploy/config.example.yaml`](../deploy/config.example.yaml) shows the format.

**Local commands** run in the container or pod, as the server's user: `obs-srv admin-key gen --name N [--expires 90d|YYYY-MM-DD]`, `obs-srv admin-key revoke --name N`, `obs-srv admin-password reset --name N [--stdin]` (creates the account if it is missing) and `obs-srv seed check FILE`. The first three take `[--data-dir DIR]`. They refuse to run as another owner of the catalog files, and root may not create a catalog in a directory it does not own: root-owned `-wal` files would stop the server from writing. A running server applies their change within a few seconds.

## Local Docker (default)

The compose file is `deploy/compose/docker-compose.yaml`, in the release archive as in the source tree. It pulls the published image `ghcr.io/foolzzz/obs-srv:$OBS_VERSION` (no build, no source needed); `OBS_IMAGE` replaces the whole image name, for example `obs-srv:local` after a local build. Release images are multi-arch (`linux/amd64`, `linux/arm64`); the tag `latest` points at the newest release that is not a prerelease, but pin a version for anything you keep. The project name is `obssrv`, so Compose does not claim a container that is already named `obs-srv`. The data volume is `obs-srv-data`, mounted at `/data`; Docker names it `obssrv_obs-srv-data`. Set `COMPOSE_PROJECT_NAME` to run a second stack; the volume and containers are prefixed with that name.

### From a release, step by step

Everything operational is `obs-srv`, `obs-cli`, `docker compose` and `curl`; no make and no source tree.

```bash
# 1. the release archive (README: Download the release) and its tag
export OBS_VERSION=vX.Y.Z
cd obs-srv_${OBS_VERSION#v}_<os>_<arch>

# 2. start: no config file is needed
docker compose -f deploy/compose/docker-compose.yaml up -d

# 3. the initial admin password, then log in (it asks for a new password at once)
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /data/initial-admin-password
obs-cli admin login

# 4. vaults, a user and keys, your notes
obs-cli admin vault add default --description "General knowledge and memory"
obs-cli admin vault add recipes --description "Recipes and menus"
obs-cli admin user add alice
obs-cli admin key add --user alice --name laptop --vault default --vault recipes   # prints the API key once
obs-cli admin import --vault default ~/my-vault

# 5. use it
obs-cli login           # the API key printed in step 4
obs-cli status
```

The server listens on `127.0.0.1:${OBS_PORT:-8080}` only. The named volume `obs-srv-data` is mounted at `/data` and holds the catalog and the vaults. The process is the image user, uid 10001. A one-shot `data-init` container chowns `/data` to `10001:10001` and chmods it 700 before `obs-srv` starts, because a new named volume is owned by root.

An optional seed directory, `${OBS_SEED_DIR:-./seed}` (`deploy/compose/seed`, gitignored), is mounted read-only at `/etc/obs-srv`, and `config.yaml` in it is the seed (`OBS_SEED=/etc/obs-srv/config.yaml`). Without it the server starts with no vaults and the initial admin account, as in the steps above. Use a seed to carry over the config of an earlier version or to pre-create vaults and keys; see [The data directory](#the-data-directory) for the rules. Create admin keys and reset passwords inside the container, never through sudo on the host:

```bash
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key gen --name me
```

`docker compose -f deploy/compose/docker-compose.yaml down` stops and removes the containers and leaves the volume. Add `-v` to delete the volume, which deletes the catalog and every vault with it. `OBS_SEED_DIR` overrides the seed directory (absolute, or relative to the compose file). `OBS_READONLY` is passed through (default `false`).

### Vaults and import

A vault is a directory `/data/vaults/<name>` in the volume (unless the catalog gives it another directory) with its own git repository and index. `obs-cli admin import --vault NAME DIR` uploads a vault directory (hidden entries and `.git` included, no links) over the admin API and swaps it in as the content of the vault, which must exist; the other vaults keep serving. Without `--force` the vault must be empty (a new vault is). With `--force` the old content is kept next to the vault as `.NAME.replaced-<time>` and the command prints where; delete it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv rm -rf /data/vaults/.NAME.replaced-<time>` when you no longer need it. The upload is extracted with strict checks: regular files and directories only; no absolute paths or `..`; no links of any kind; no duplicate paths; no `.git` component anywhere but at the very top, in any spelling git might read as one (`.GIT`, `git~1`, a trailing dot, invisible characters), because a repository nested in the vault is a way to make git run a program named in its config, so `obs-cli admin import` refuses such a directory before uploading and the server refuses it again; paths at most 64 directories deep; and caps on entries (the directories the extraction creates count) and bytes (`OBS_IMPORT_MAX_FILES`, `OBS_IMPORT_MAX_BYTES`, 200000 entries and 2 GiB by default; the compressed upload is capped too), extracted into a staging directory beside the vault on the same volume. One import runs at a time per server (a second gets 409), and an upload that makes no progress for a minute is dropped. A top-level `.git` keeps its history and objects but its config, hooks and alternates are dropped (they can name programs to run); only how the repository is stored (`core.repositoryformatversion`, `extensions.objectformat`, `extensions.refstorage`) is carried over, so sha256 and reftable repositories stay readable (any other repository extension, such as a partial clone, is refused with 400), and stale `*.lock` files are removed. Everything git runs for the server also has `core.fsmonitor`, submodule recursion and hooks switched off. After the swap the repository is probed (HEAD resolves, status runs) and the old vault is put back if it does not work. A vault is empty for `import` without `--force` only if it has no commit or only the server's own initial one: a vault whose notes were all deleted still has history and counts as content. A failure at any step leaves the old vault intact and serving; a swap interrupted by a crash is repaired at the next start. Imports are audited (`vault.import`).

`obs-cli admin vault list` shows each vault's readiness, notes, size on disk and newest commit. `obs-cli admin vault remove` removes the vault and its spaces from the catalog; its data stays on disk, and the audit entry keeps the removed definition. Zero vaults are allowed.

Spaces (partitions of a vault by path prefix, with write, git, search and untrusted rules) are managed with `obs-cli admin space list|add|update|remove --vault V`. A change applies at once and reindexes only that vault.

### Backup and restore

A complete backup is two things: each vault's data, and the catalog (users, keys, spaces, admin credentials, audit log). Back up both.

```bash
obs-cli admin backup  --vault default      # obs-srv-default-YYYY-MM-DD.bundle: every ref of the vault
obs-cli admin archive --vault default      # obs-srv-default-YYYY-MM-DD.tar.gz: the whole vault directory
obs-cli admin catalog-backup -o obs-srv-catalog.db     # a consistent copy of the catalog
```

The vault backups are taken consistently: the server holds the vault's write lock while it writes a snapshot to a temporary file (in `/tmp` of the container), releases the lock, then sends the file, so writers wait only for the snapshot and never for the download. The bundle is committed history only; API writes are committed immediately and edits made outside the API after `OBS_EXTERNAL_QUIET` (default 60s). It leaves out the files git does not track (spaces with git turned off); the archive has everything, `.git` included. A bundle plus an archive is a complete backup of a vault, and the archive alone also restores everything. Each successful call is logged, counted (`obs_admin_requests_total{op="backup"|"archive"}`) and audited (`vault.backup`, `vault.archive`, with the source address, in the catalog's audit log, so `obs-cli admin audit` lists them), and if that record cannot be written the call fails before any data is sent. An admin credential can read every vault this way. The snapshot is written to a private (0700) directory under `/tmp`, removed after the download and on every failure path; at most two run per vault at once (429 beyond), and a download that stalls for 30 seconds is dropped.

`catalog-backup` is a SQLite file made with `VACUUM INTO` (a consistent online copy; audited as `catalog.backup`). It holds the key and password hashes: keep it as a secret.

Restore a vault by unpacking and importing:

```bash
git clone obs-srv-default-2026-12-01.bundle /tmp/restore                  # from a bundle
# or: mkdir /tmp/restore && tar -C /tmp/restore -xzf obs-srv-default-2026-12-01.tar.gz
obs-cli admin import --vault default --force /tmp/restore
```

### Restoring the catalog

Stop the server, put the backup file at `<data dir>/obs-srv.db` (mode 0600, owned by the server user, uid 10001 in the image), delete `obs-srv.db-wal` and `obs-srv.db-shm`, and start. On Docker, with the file in the current directory:

```bash
docker compose -f deploy/compose/docker-compose.yaml stop obs-srv
docker run --rm -v obssrv_obs-srv-data:/data -v "$PWD":/backup:ro alpine:3.20 sh -c \
  'cp /backup/obs-srv-catalog.db /data/obs-srv.db && chown 10001:10001 /data/obs-srv.db && chmod 600 /data/obs-srv.db && rm -f /data/obs-srv.db-wal /data/obs-srv.db-shm'
docker compose -f deploy/compose/docker-compose.yaml start obs-srv
```

On Kubernetes, use the recovery pod (see [Restoring the catalog on Kubernetes](#restoring-the-catalog-on-kubernetes)).

### Upgrade

Set the new tag and recreate the container. The volume is reused.

```bash
export OBS_VERSION=vX.Y.Z
docker compose -f deploy/compose/docker-compose.yaml pull
docker compose -f deploy/compose/docker-compose.yaml up -d
```

### Upgrading from a version before the catalog

A version that kept its settings in a config file (and its notes in the `/vault` volume) cannot be upgraded in place. Start a new deployment with a new volume and the `/data` layout, and move the data over:

1. Keep the old deployment running. Back up each old vault (`obs-cli admin archive --vault NAME`, or a tar of the old directory) and keep a copy of the old config file.
2. Start the new deployment next to it, for example `COMPOSE_PROJECT_NAME=obssrv2 OBS_PORT=8081 OBS_ADMIN_PORT=6067 docker compose -f deploy/compose/docker-compose.yaml up -d`, with the old config as its seed: point the seed directory at the OLD config directory, `OBS_SEED_DIR=/path/to/old/deploy/compose/config`, so that its git history (the old admin audit) is imported with it as audit entries; copying only `config.yaml` into `deploy/compose/seed/` also works but leaves that history behind. Check it first with `obs-srv seed check FILE`. The seed keeps users, API keys, admin keys and the old four spaces; the process settings in it (`allowed_hosts`, `allowed_origins`, `max_read_bytes`, `external_author`, `timezone`) become environment variables (`OBS_ALLOWED_HOSTS` and so on), which the server warns about. A config without `vaults:` (the old single vault at the volume root) becomes the vault `default` in `/data/vaults/default`.
3. Import each old vault's data into its new vault: `obs-cli admin import --vault NAME --force DIR`, where `DIR` is the unpacked backup (`git clone` of a bundle, or `tar -xzf` of an archive) or the old directory.
4. Verify, switch the clients to the new deployment, and keep the old deployment until you have confirmed everything.

On Kubernetes see [Upgrading an existing cluster](#upgrading-an-existing-cluster).

### Admin interface

The admin interface (vaults, spaces, users, API keys, import, backups) is a second listener on port 6066. The compose file sets `OBS_ADMIN_LISTEN=0.0.0.0:6066` with `OBS_ADMIN_ALLOW_PUBLISHED=true` inside the container and publishes it as `127.0.0.1:${OBS_ADMIN_PORT:-6066}:6066`: loopback of the host only, never all interfaces. Docker can only publish a port the process listens on from the container's own network, which is why the container listens on `0.0.0.0` (that needs the switch); the host side is what keeps it private. The binary's own default is `off`, and without `OBS_ADMIN_ALLOW_PUBLISHED` any non-loopback address makes the server refuse to start. If you set the switch, the server logs a warning. Publishing the port on all interfaces would expose the admin API to the network, leaving the admin credentials as the only protection: a 256-bit generated key, or an account password that only the limit on failed attempts (three in a minute from one address, then five minutes of 429 for failed attempts only) keeps from being guessed. The admin interface does not check the `Host` or `Origin` header: where it listens and the admin credentials are its protection.

There is no default password. On the first start with the admin listener on, if the catalog has no admin key and no admin account and never had one, the server creates the account `admin` with a random password (it must be changed at the first login), stores only the bcrypt hash, and writes the password to `/data/initial-admin-password` (mode 0600; the log names only the path). Read it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /data/initial-admin-password`; the first login must change it (at least 12 characters), and the file is deleted when the password is changed (`obs-cli admin passwd` or `obs-srv admin-password reset`). Revoking every credential later does not bring the initial account back. A failed-login block can be triggered by any local program or web page that reaches the port; admin keys and existing sessions keep working. `obs-srv admin-password reset --name admin` (inside the container, like `admin-key`) sets a new password when it is lost, and ends that account's sessions. Admin keys remain available for automation. `obs-cli admin login` saves the session token (12 hours) or key as `api_key`, with the address, in an `admin:` entry of the obs-cli config (mode 0600; `api_key_file` there, from earlier versions, still works); `OBS_ADMIN_URL`, `OBS_ADMIN_KEY` and `OBS_ADMIN_KEY_FILE` override it, and `obs-cli admin logout` removes it. Plain http is only accepted to a loopback host; use https for anything else.

Every successful change is a row in the catalog's audit log, in the same transaction as the change: admin API calls, local commands and the seed import, plus logins (`admin.login`), password changes (`admin.passwd`, `admin-password.reset`), the initial account (`admin-account.initial`), `vault.backup`, `vault.archive`, `vault.import` and `catalog.backup`. `obs-cli admin audit [--limit N] [--before ID]` lists them, newest first; entries have an id and an optional JSON detail. Failed attempts (bad credentials, refused changes) are only logged and counted. No key, hash or password appears in the audit log or in the logs.

### Host bind mount

The compose file has a commented mount, `${OBS_DATA_DIR_HOST}:/data`. Using it shares that directory with every other program that can read it, it must be on a local filesystem (the catalog uses SQLite WAL), and on macOS it is slow: Docker Desktop forwards writes through its file share, about 20x slower than the Linux filesystem of a named volume. If you switch to it, drop `data-init`. That container would chown the host directory to uid 10001.

### macOS Docker Desktop

Prefer the named volume. At very high concurrency (32 parallel clients) Docker Desktop's port forwarding drops about 7% of connections. Those failures are in the forwarder, not in obs-srv. Agent workloads of 1 to 8 clients are fine.

## Kubernetes

The base manifests are a StatefulSet with a 1Gi `ReadWriteOnce` volume mounted at `/data`, `fsGroup: 10001`, a ClusterIP Service, and the seed Secret. The volume holds the catalog `/data/obs-srv.db` and the vaults in `/data/vaults/<name>`; it is the claim created by `volumeClaimTemplates` (`data` on pod `obs-srv-0`, so the claim is `data-obs-srv-0`), not a host directory. Use block storage, not NFS: the catalog uses SQLite WAL. Secret `obs-srv-config` (generated from `deploy/k8s/base/config.yaml`) is mounted read-only at `/etc/obs-srv` (`optional: true`) and the server runs with `OBS_SEED=/etc/obs-srv/config.yaml`. It is only a seed: imported once, on the first start with an empty catalog, and never read again (the server logs a notice if it changes). There is no init container. The base seed has one vault, `default`, with `spaces: []` (the whole vault is one area) and no keys. Applying the manifests is described in the README.

### From a release, step by step

The release archive (README: Download the release) carries `deploy/k8s`. You need `kubectl` and the release's `obs-cli`; there is no make and no source tree. The published image is used through the release overlay.

```bash
# 1. the release tag (the base seed needs no edit: it creates the vault "default" and no keys)
$EDITOR deploy/k8s/overlays/release/kustomization.yaml   # only in a source checkout: the overlay in a release archive already names that release

# 2. deploy (add -n <namespace> to every kubectl command if you use one)
kubectl apply -k deploy/k8s/overlays/release
kubectl rollout status statefulset/obs-srv

# 3. the initial admin password, then log in through a port-forward to the pod's loopback
kubectl exec obs-srv-0 -- cat /data/initial-admin-password
kubectl port-forward pod/obs-srv-0 6066 &            # or in another terminal
obs-cli admin login                                  # asks for a new password at once

# 4. users, keys, your notes
obs-cli admin user add alice
obs-cli admin key add --user alice --name laptop --vault default     # prints the API key once
obs-cli admin import --vault default ~/my-vault

# 5. use it: forward the API port and log in with the key
kubectl port-forward svc/obs-srv 8080 &
obs-cli login
```

The overlay is `deploy/k8s/overlays/release`; `kubectl kustomize deploy/k8s/overlays/release` shows what it applies. CI renders it on every change.

`make k8s-e2e` (developers, from a clone) deploys the base to a throwaway namespace and checks it on a real cluster. CI runs it on kind. See [Check it on a cluster](#check-it-on-a-cluster).

### Image

The base uses the image name `obs-srv:latest` with `imagePullPolicy: IfNotPresent`. That name is not on a public registry, so the base alone needs the image on the nodes. The release overlay (above) points it at the published image. For your own build, make the image available to the nodes, or point the manifest at a registry.

Load a local build into kind:

```bash
docker build -f deploy/docker/Dockerfile -t obs-srv:latest .     # from a clone
kind load docker-image obs-srv:latest --name <cluster>
```

For k3s, import it on the node: `docker save obs-srv:latest | sudo k3s ctr images import -`. For containerd on any node, `ctr -n k8s.io images import`.

Each release publishes `ghcr.io/foolzzz/obs-srv:<version>` (for example `v0.1.0`); `deploy/k8s/overlays/release` already names it (the archive of a release has that release's tag in it; in a source checkout set its `newTag`), and the ingress and storage-class overlays are built on it, so following them never renders `obs-srv:latest`. Prefer a version tag over `latest`.

For any registry, push the image, then set the name in an overlay with kustomize `images:`. The manifests stay unchanged:

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../../base
images:
  - name: obs-srv
    newName: ghcr.io/foolzzz/obs-srv   # or your own registry
    newTag: vX.Y.Z
```

A private registry also needs an image pull secret on the pod. Add it with a patch.

### Storage class

The claim does not set `storageClassName`, so it uses the cluster's default StorageClass. On a cluster with no default, the pod stays `Pending` with an unbound claim. `deploy/k8s/overlays/storage-class` is an example overlay that pins a class. Replace `fast-ssd` with a name from `kubectl get storageclass`, then apply it instead of the base:

```bash
kubectl apply -k deploy/k8s/overlays/storage-class
```

The patch adds the field to the volumeClaimTemplate:

```yaml
patches:
  - target:
      kind: StatefulSet
      name: obs-srv
    patch: |-
      - op: add
        path: /spec/volumeClaimTemplates/0/spec/storageClassName
        value: fast-ssd
```

Kubernetes does not allow changing `volumeClaimTemplates` on an existing StatefulSet, so choose the class on first install. CI renders the overlay on every change.

### In-cluster access

By default the server does not restrict the `Host` header, so a client can use any name that resolves to the Service: `obs-srv` (same namespace only), `obs-srv.<namespace>`, `obs-srv.<namespace>.svc`, or `obs-srv.<namespace>.svc.cluster.local`. Every data endpoint needs an API key, and the unauthenticated endpoints reveal nothing, so the key is the protection.

`OBS_ALLOWED_HOSTS` and `OBS_ALLOWED_ORIGINS` (comma-separated environment variables; they were the YAML keys `allowed_hosts` and `allowed_origins`) are optional hardening. When `OBS_ALLOWED_HOSTS` is set, the server compares the host name only (port and case ignored, no wildcards) and an unlisted name gets `403 host not allowed`, even with a valid API key. They are process settings, not catalog data: set them in the StatefulSet's environment and restart. With an overlay that survives the next `kubectl apply -k`:

```yaml
patches:
  - target:
      kind: StatefulSet
      name: obs-srv
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/env/-
        value:
          name: OBS_ALLOWED_HOSTS
          value: obs-srv.<namespace>.svc,obs-srv.<namespace>.svc.cluster.local
```

The seed Secret does not carry them: the server only warns about a seed that sets them without the environment doing so.

`/healthz` and `/readyz` skip the optional `Host` check. `/metrics` is not on the API port: it is served on `OBS_METRICS_LISTEN` (default `off`; compose sets `127.0.0.1:9464` inside the container and the StatefulSet `0.0.0.0:9464`).

Search metric: `obs_srv_search_total{op,caller,outcome}` counts successful search-type calls, `op` being `search` or `grep` (called over REST or as MCP tools), with `outcome` `hit` or `empty`; errors are not counted. A search over several vaults counts once, with the total across vaults. Use it to see how often searches come back empty, for example `sum(rate(obs_srv_search_total{outcome="empty"}[1h])) / sum(rate(obs_srv_search_total[1h]))`.

For the same calls the `request` log line has two more fields, `results` (the number of matches; for `search` the total before the limit) and `query` (the query string or grep pattern as the client sent it). Note that search queries therefore appear in the request log; other requests log neither field. An MCP request that carries several tool calls (a JSON-RPC batch) logs one line per search or grep call, sharing the request id, with `op` set to `search` or `grep` instead of `mcp`.

### Admin interface

The admin interface listens on the pod's loopback, `127.0.0.1:6066` (`OBS_ADMIN_LISTEN` in the StatefulSet; no `OBS_ADMIN_ALLOW_PUBLISHED`). The Service and the ingress overlay do not carry that port. Read the initial admin password in the pod, forward the port, and use a local `obs-cli`:

```bash
kubectl exec obs-srv-0 -- cat /data/initial-admin-password     # add -n <namespace> if you use one
kubectl port-forward pod/obs-srv-0 6066                        # keep running in another terminal
obs-cli admin login                                            # http://127.0.0.1:6066 is the default; asks for a new password
obs-cli admin backup --vault default
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me      # optional: an admin key for automation, printed once
```

A port-forward ends in the pod's own loopback, which is why it reaches a listener that no Service exposes. Keep it open only as long as you need it.

### Upgrading an existing cluster

An install from a version that kept its settings in a config file (the claim `vault-obs-srv-0` mounted at `/vault`) cannot be upgraded in place: `volumeClaimTemplates` cannot change on an existing StatefulSet, and the layout differs. Deploy the new version next to it, in another namespace, with a new claim, and move the data:

1. Take each old vault's data: `obs-cli admin archive --vault NAME` through the old admin interface, or, for a version without one, `kubectl exec obs-srv-0 -- tar -C /vault -czf - . > before-upgrade.tar.gz`. Keep the old config file too (the old Secret, or `/vault/.obs-srv/config.yaml` on the old claim).
2. Replace `deploy/k8s/base/config.yaml` with the old config file, so that it becomes the seed, and check it with `obs-srv seed check FILE` (point `OBS_DATA_DIR` at a scratch directory). The seed keeps users, API keys, admin keys and the old four spaces. A config without `vaults:` (the old single vault at the claim root) becomes the vault `default` in `/data/vaults/default`. Its process settings (`allowed_hosts` and the others) become environment variables ([In-cluster access](#in-cluster-access)).
3. `kubectl apply -k deploy/k8s/overlays/release -n <new namespace>`, then import each vault, with `obs-cli admin login` through a port-forward (see above):

   ```bash
   mkdir /tmp/restore && tar -C /tmp/restore -xzf before-upgrade.tar.gz
   obs-cli admin import --vault default --force /tmp/restore
   ```
4. Verify, switch the clients, and keep the old namespace until you have confirmed everything.

### A seed the server refuses

A seed with any error, or with a vault whose directory cannot be created or served, makes the server refuse to start on the first start (the pod restarts in a loop; `kubectl logs obs-srv-0` names the problem). The seed's vaults are prepared before the import commits, so nothing has been written and the catalog is still new: fix `deploy/k8s/base/config.yaml` (check it with `obs-srv seed check FILE`, which also checks that each vault directory can be created), `kubectl apply -k` again and `kubectl rollout restart statefulset/obs-srv`. Once a seed has been imported, or the catalog has been used, the seed is not read again, and editing the Secret changes nothing.

### Restoring the catalog on Kubernetes

If the catalog is lost or damaged, restore a `catalog-backup` file through the recovery pod (`deploy/k8s/tools/recovery-pod.yaml`, which only mounts the claim `data-obs-srv-0` at `/data`; imports and backups do not need it):

```bash
image=$(kubectl get statefulset obs-srv -o jsonpath='{.spec.template.spec.containers[0].image}')
kubectl scale statefulset obs-srv --replicas=0 && kubectl wait --for=delete pod/obs-srv-0 --timeout=180s
sed "s|__IMAGE__|$image|" deploy/k8s/tools/recovery-pod.yaml | kubectl apply -f -
kubectl wait --for=condition=Ready pod/obs-srv-recovery --timeout=180s
kubectl cp obs-srv-catalog.db obs-srv-recovery:/data/obs-srv.db
kubectl exec obs-srv-recovery -- sh -c 'chmod 600 /data/obs-srv.db && rm -f /data/obs-srv.db-wal /data/obs-srv.db-shm'
kubectl delete pod obs-srv-recovery
kubectl scale statefulset obs-srv --replicas=1
```

Add `-n <namespace>` to each kubectl command if you use one. The file must end up owned by the server user (uid 10001, the recovery pod's user) with mode 0600.

### Import, backup and restore

They are the admin commands, through the port-forward to the pod's port 6066, exactly as on Docker (see [Vaults and import](#vaults-and-import) and [Backup and restore](#backup-and-restore) above for what they do and check):

```bash
kubectl port-forward pod/obs-srv-0 6066 &
obs-cli admin import --vault default ~/my-vault           # empty vault; --force replaces and keeps the old content
obs-cli admin backup  --vault default
obs-cli admin archive --vault default
obs-cli admin catalog-backup -o obs-srv-catalog.db
```

On Kubernetes the previous content kept by `import --force` is a directory `/data/vaults/.NAME.replaced-<time>` on the claim; remove it with `kubectl exec obs-srv-0 -- rm -rf /data/vaults/.NAME.replaced-<time>` when you no longer need it. The staging directory for an upload is also on the claim, next to the vault, so the claim needs room for the upload once more while it is imported. Back up the vaults and the catalog: both are needed. A volume snapshot of the claim, taken outside this service, is the other option. To restore the catalog see [Restoring the catalog on Kubernetes](#restoring-the-catalog-on-kubernetes).

### Check it on a cluster

`make k8s-e2e` (developers; from a clone) runs `deploy/k8s/e2e.sh` against the cluster in `KUBECONFIG`. It needs the image `IMAGE` (default `obs-srv:e2e`) loaded on the nodes, plus `kubectl`, `docker`, `go`, `git`, and `curl`. With kind:

```bash
kind create cluster --name obs-srv-e2e
docker build -f deploy/docker/Dockerfile -t obs-srv:e2e .
kind load docker-image obs-srv:e2e --name obs-srv-e2e
make k8s-e2e
```

The script builds a temporary overlay (image `IMAGE`, a seed in the format of an earlier version's config with one caller and a freshly generated token, the vault `default`, no `OBS_ALLOWED_HOSTS`) and applies it to namespace `obs-e2e` (`NS`). It checks:

- The pod becomes Ready and the claim binds, the seed was imported into an empty catalog, and the catalog and the initial admin password are on the volume.
- A note can be written, read, and found by search through `kubectl port-forward` (local port 18181, or `PORT`), and the write is a git commit in the pod.
- The note and its history survive deleting the pod.
- The admin interface: an admin key created in the pod, a local `obs-cli admin login` through a port-forward to the pod's port 6066, `admin import` refusing a non-empty vault without `--force` and importing `testdata/vault` with its `.git` and keeping the replaced content (the API note count matches the local count), the backup bundle cloning and the archive extracting, a user and key added with it, the new key working over the main port at once, an admin key refused on the main port and an API key refused on the admin interface, revoke giving 401 within 10 seconds, the audit listing it, a space change taking effect at once, the catalog backup being a SQLite file, the Service not carrying port 6066, and the catalog and its audit log surviving a pod restart without being re-seeded.
- A pod in the namespace gets 200 from `obs-srv`, `obs-srv.<namespace>.svc` and `obs-srv.<namespace>.svc.cluster.local` (no `OBS_ALLOWED_HOSTS`). Rejection of an unlisted `Host` when the list is set is a Go test (`TestHostCheck`). This step pulls `curlimages/curl` (`CURL_IMAGE` to override).

The namespace is deleted on exit unless `KEEP=1`. The files under `deploy/k8s` are not changed.

## Native binary

The binary is not isolated from other programs. Point `OBS_DATA_DIR` at a directory this process alone should write, on a local filesystem. Do not point it at a vault another application has open. The catalog is created in it, and vaults go to `<data dir>/vaults/<name>`.

Use the `obs-srv` and `obs-cli` binaries from the release archive (README: Download the release). No config file is needed:

```bash
export OBS_DATA_DIR=/tmp/obs-srv-data
export OBS_LISTEN=127.0.0.1:8080
export OBS_ADMIN_LISTEN=127.0.0.1:6066
obs-srv serve
```

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. The client uses `OBS_URL` and `OBS_API_KEY` (or `obs-cli login`).

The admin interface is off by default. With `OBS_ADMIN_LISTEN` set, the first start creates the account `admin` and writes its random password to `$OBS_DATA_DIR/initial-admin-password`; `obs-cli admin login` asks for it and for a new one. `obs-srv admin-key gen --name me` creates an admin key (it works on the same data directory, `OBS_DATA_DIR` or `--data-dir DIR`, as the user that owns it). To start with vaults and keys in place, or to carry over an old config file, set `OBS_SEED` to a YAML seed such as a copy of `deploy/config.example.yaml` (replace the placeholder key hash; `obs-srv gen-token` prints a key and its hash) before the first start.
