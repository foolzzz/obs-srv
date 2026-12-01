# Deploying obs-srv

obs-srv owns its data. The vault is not a directory shared with Obsidian or any other program. Locally it lives in a Docker named volume. On Kubernetes it lives in the PersistentVolumeClaim the StatefulSet creates. A native binary uses a directory you choose, which is not isolated.

Copy bundles off the machine that runs the service. A disk failure there takes the volume with it.

## Local Docker (default)

The compose file is `deploy/compose/docker-compose.yaml`. The project name is `obssrv`, so Compose does not claim a container that is already named `obs-srv`. The vault volume in that file is `obs-srv-vault`. Docker names it `obssrv_obs-srv-vault`. Set `COMPOSE_PROJECT_NAME` to run a second stack; the volume and containers are prefixed with that name.

The server listens on `127.0.0.1:${OBS_PORT:-8080}` only. The config file is bind-mounted read-only at `/etc/obs-srv/config.yaml`. The process is the image user, uid 10001. A one-shot `vault-init` container chowns the volume to `10001:10001` before `obs-srv` starts, because a new named volume is owned by root.

```bash
cp deploy/config.example.yaml deploy/compose/config.yaml
# replace the placeholder token hash; generate a token and hash with:
#   docker run --rm obs-srv:local gen-token
# (the README has a copy-pasteable sequence that writes the file for you)
make compose-up
```

`make compose-down` stops and removes the containers. It leaves the volume in place. `docker compose -f deploy/compose/docker-compose.yaml down -v` deletes the volume and the vault with it.

`OBS_CONFIG_FILE` overrides the config path (absolute, or relative to the compose file). `OBS_IMAGE` overrides the image tag (default `obs-srv:local`). `OBS_READONLY` is passed through (default `false`).

### First-time import

`make vault-import SRC=<dir>` stops `obs-srv`, copies `SRC` into the volume (`cp -a`, so `.git` and hidden directories are kept), chowns the tree to `10001:10001`, starts the service, and waits for `/readyz`.

`SRC` must be a directory. If the volume already has any file, the target refuses unless `FORCE=1`, which deletes the volume contents first and then copies.

```bash
make vault-import SRC=testdata/vault
```

An empty volume, started with `make compose-up` and no import, is initialized by the server: `git init`, then a first commit of the files that belong in git.

### Export

`make vault-export DEST=<dir>` copies the volume out, including `.git` and hidden directories. `DEST` must not already contain files. The copy is owned by the user who runs make. The service keeps running.

### Backup

`make vault-backup` writes a git bundle of every ref (`git bundle create - --all`). The default file is `obs-srv-YYYY-MM-DD.bundle` in the current directory. Set `OUT` to choose the path.

```bash
make vault-backup OUT=obs-srv-2026-12-01.bundle
```

The bundle is committed history only. It does not include uncommitted files. API writes are committed immediately. Edits made outside the API are committed after `OBS_EXTERNAL_QUIET` (default 60s). Zones that are not stored in git (the built-in `inbox/` and `generated/` zones) are absent from the bundle. Use `vault-archive` (below) or `vault-export` when you need the work tree as it sits on disk, and copy the backups to another disk or to object storage.

`make vault-archive` writes a gzip tar of the whole volume, including the files git does not track (`inbox/`, `generated/`) and the `.git` directory itself. The default file is `obs-srv-YYYY-MM-DD.tar.gz`; set `OUT` to choose the path. A bundle plus an archive is a complete backup; the archive alone also restores everything.

`make vault-status` prints the volume's size and the last three commits.

The vault targets need Docker, Python 3 (to read `docker compose config`), and `curl` (the import target waits on `/readyz`). Backup and status install `git` inside a throwaway `alpine:3.20` container; archive only needs `tar` from that image.

### Restore

```bash
git clone obs-srv-2026-12-01.bundle /tmp/vault-restore
make vault-import SRC=/tmp/vault-restore FORCE=1
```

From an archive:

```bash
mkdir /tmp/vault-restore && tar -C /tmp/vault-restore -xzf obs-srv-2026-12-01.tar.gz
make vault-import SRC=/tmp/vault-restore FORCE=1
```

`FORCE=1` is required when the volume already has files. Omit it for an empty volume.

### Upgrade

Rebuild the image and recreate the container. The volume is reused.

```bash
make docker
make compose-up
```

`make docker` tags `obs-srv:local`. `make compose-up` runs `docker compose up -d --build`.

### Host bind mount

The compose file has a commented mount, `${OBS_VAULT_DIR_HOST}:/vault`. Using it shares that directory with every other program that can read it, and on macOS it is slow: Docker Desktop forwards writes through its file share, about 20x slower than the Linux filesystem of a named volume. If you switch to it, drop `vault-init`. That container would chown the host directory to uid 10001.

### macOS Docker Desktop

Prefer the named volume. At very high concurrency (32 parallel clients) Docker Desktop's port forwarding drops about 7% of connections. Those failures are in the forwarder, not in obs-srv. Agent workloads of 1 to 8 clients are fine.

## Kubernetes

The base manifests are a StatefulSet with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, `fsGroup: 10001`, a ClusterIP Service, and the config Secret. Applying them is described in the README. The volume is the claim created by `volumeClaimTemplates` (`vault` on pod `obs-srv-0`). It is not a host directory.

Import a directory into the running pod, then restart so the process reads a settled tree:

```bash
kubectl cp <dir>/. obs-srv-0:/vault/
kubectl delete pod obs-srv-0
```

`kubectl cp` needs the pod to be running. The container runs as uid 10001, and the volume is group-writable via `fsGroup`, so the copy is owned by that user. Restarting the pod (the StatefulSet recreates it) makes the server load the tree. If the copy includes a `.git` directory, the server uses that repository. If it does not, the server initializes one on startup.

For a clean import before the process starts, use an init container that mounts the same claim at `/vault` and copies into it (`cp -a /import/. /vault/`). The pod sets `runAsNonRoot`, so the init container also runs as uid 10001 and the claim must already be writable by that uid. The base manifests do not ship an init container.

Back up committed history from the pod. The redirect is local: the bundle is written on the machine where you run kubectl.

```bash
kubectl exec obs-srv-0 -- git -C /vault bundle create - --all > backup.bundle
```

Copy `backup.bundle` off the cluster. Restore by cloning it and importing again. A volume snapshot of the claim is the other backup, taken outside this service.

## Native binary

The binary is not isolated from other programs. Point `OBS_VAULT_DIR` at a directory this process alone should write. Do not point it at a vault another application has open.

```bash
make build
cp deploy/config.example.yaml /tmp/obs-srv-config.yaml
# replace the placeholder token hash
export OBS_VAULT_DIR=/tmp/obs-srv-vault
export OBS_CONFIG=/tmp/obs-srv-config.yaml
export OBS_LISTEN=127.0.0.1:8080
./bin/obs-srv gen-token
./bin/obs-srv serve
```

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. The client uses `OBS_URL` and `OBS_TOKEN`.
