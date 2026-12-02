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

To run a published image instead, set `OBS_IMAGE` and skip the build. `--build` would rebuild from source and tag the result with the `OBS_IMAGE` name, so do not use `make compose-up` here:

```bash
export OBS_IMAGE=ghcr.io/foolzzz/obs-srv:vX.Y.Z
docker pull "$OBS_IMAGE"
docker compose -f deploy/compose/docker-compose.yaml up -d --no-build
```

Release images are multi-arch (`linux/amd64`, `linux/arm64`). The tag `latest` points at the newest release that is not a prerelease.

### Host bind mount

The compose file has a commented mount, `${OBS_VAULT_DIR_HOST}:/vault`. Using it shares that directory with every other program that can read it, and on macOS it is slow: Docker Desktop forwards writes through its file share, about 20x slower than the Linux filesystem of a named volume. If you switch to it, drop `vault-init`. That container would chown the host directory to uid 10001.

### macOS Docker Desktop

Prefer the named volume. At very high concurrency (32 parallel clients) Docker Desktop's port forwarding drops about 7% of connections. Those failures are in the forwarder, not in obs-srv. Agent workloads of 1 to 8 clients are fine.

## Kubernetes

The base manifests are a StatefulSet with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, `fsGroup: 10001`, a ClusterIP Service, and the config Secret. Applying them is described in the README. The volume is the claim created by `volumeClaimTemplates` (`vault` on pod `obs-srv-0`, so the claim is `vault-obs-srv-0`). It is not a host directory.

`make k8s-e2e` deploys the base to a throwaway namespace and checks it on a real cluster. CI runs it on kind. See [Check it on a cluster](#check-it-on-a-cluster).

The `k8s-vault-*` targets below act on the current kubectl context. Set `NS=<namespace>` to use another namespace, and `KUBECONFIG` to use another cluster.

### Image

The manifest uses `obs-srv:latest` with `imagePullPolicy: IfNotPresent`. That name is not on a public registry. Make the image available to the nodes, or point the manifest at a registry.

Load a local build into kind:

```bash
make docker OBS_IMAGE=obs-srv:latest
kind load docker-image obs-srv:latest --name <cluster>
```

For k3s, import it on the node: `docker save obs-srv:latest | sudo k3s ctr images import -`. For containerd on any node, `ctr -n k8s.io images import`.

Each release publishes `ghcr.io/foolzzz/obs-srv:<version>` (for example `v0.1.0`). Point the manifests at it with an overlay, as shown below, using `newName: ghcr.io/foolzzz/obs-srv` and `newTag: <version>`. Prefer a version tag over `latest`.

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

The server checks the `Host` header against `allowed_hosts`. The check compares the host name only: the port is ignored, case is ignored, and there are no wildcards. A client that calls the Service sends the name in its URL as `Host`, so each name it may use must be listed.

| URL host | Works when listed |
| --- | --- |
| `obs-srv` (same namespace only) | `obs-srv` (in the base config) |
| `obs-srv.<namespace>` | `obs-srv.<namespace>` |
| `obs-srv.<namespace>.svc` | `obs-srv.<namespace>.svc` |
| `obs-srv.<namespace>.svc.cluster.local` | `obs-srv.<namespace>.svc.cluster.local` |

An unlisted name gets `403 host not allowed`, even with a valid token. Add the names your clients use to `allowed_hosts` in `deploy/k8s/base/config.yaml` and reapply. The Secret name changes with its content, so the StatefulSet rolls and the pod restarts.

`kubectl port-forward` clients use `localhost` or `127.0.0.1`, which the base config allows.

`/healthz` and `/readyz` skip the `Host` check. `/metrics` is not on the API port: it is served on `OBS_METRICS_LISTEN` (default `127.0.0.1:9464`, `off` disables it). The probes in the StatefulSet send `Host: obs-srv` anyway.

### Import

`make k8s-vault-import SRC=<dir>` does a clean import while the server is stopped:

1. Scale the StatefulSet to 0 and wait for `obs-srv-0` to go away.
2. Start a helper pod from the same image (`deploy/k8s/tools/import-pod.yaml`: `sleep 3600`, uid, gid, and `fsGroup` 10001) that mounts the claim at `/vault`.
3. If `/vault` has any file, stop with an error unless `FORCE=1`. With `FORCE=1`, empty it first.
4. `kubectl cp <dir>/. obs-srv-import:/vault/`, so `.git` and other hidden entries are kept. The target compares the top-level entry count afterwards.
5. Delete the helper pod, scale back to 1, and wait until the pod is Ready.

If a step fails, the helper pod is deleted and the StatefulSet is scaled back to 1. With `FORCE=1`, a failure after the vault is emptied leaves it empty or partly copied. Restart from the same `SRC`.

```bash
make k8s-vault-import SRC=testdata/vault NS=obs
```

The helper pod runs the StatefulSet's image, so the image must be on the nodes. If `SRC` has a `.git` directory, the server uses that repository. If not, it initializes one on startup.

A fresh claim is empty only until the server first starts. After that it holds the server's own repository, so the first import onto a running install needs `FORCE=1`.

### Backup

`make k8s-vault-backup` writes a git bundle of every ref, taken from the running pod with `git bundle create - --all`. The default file is `obs-srv-YYYY-MM-DD.bundle` in the current directory. Set `OUT` to choose the path. The bundle is written on the machine where you run make.

```bash
make k8s-vault-backup OUT=obs-srv.bundle NS=obs
```

As with the Docker bundle, it holds committed history only. It leaves out the `inbox/` and `generated/` zones, which git does not track.

`make k8s-vault-archive` writes a gzip tar of the whole vault, `.git` included (`obs-srv-YYYY-MM-DD.tar.gz`, or `OUT`). It reads the volume while the server runs. Use the bundle and the archive together for a complete backup, and copy both off the cluster. A volume snapshot of the claim is the other option, taken outside this service.

Restore by cloning the bundle (or extracting the archive) and importing it again:

```bash
git clone obs-srv.bundle /tmp/vault-restore
make k8s-vault-import SRC=/tmp/vault-restore FORCE=1 NS=obs
```

### Check it on a cluster

`make k8s-e2e` runs `deploy/k8s/e2e.sh` against the cluster in `KUBECONFIG`. It needs the image `IMAGE` (default `obs-srv:e2e`) loaded on the nodes, plus `kubectl`, `docker`, `go`, `git`, and `curl`. With kind:

```bash
kind create cluster --name obs-srv-e2e
docker build -f deploy/docker/Dockerfile -t obs-srv:e2e .
kind load docker-image obs-srv:e2e --name obs-srv-e2e
make k8s-e2e
```

The script builds a temporary overlay (image `IMAGE`, a freshly generated token, `obs-srv.<namespace>.svc` in `allowed_hosts`) and applies it to namespace `obs-e2e` (`NS`). It checks:

- The pod becomes Ready and the claim binds.
- A note can be written, read, and found by search through `kubectl port-forward` (local port 18181, or `PORT`), and the write is a git commit in the pod.
- The note and its history survive deleting the pod.
- Import refuses a non-empty vault without `FORCE=1`, and `testdata/vault` imports with its `.git`; the API note count matches the local count.
- The backup bundle clones and the archive extracts.
- A pod in the namespace gets 200 from `obs-srv` and `obs-srv.<namespace>.svc`, and 403 from `obs-srv.<namespace>.svc.cluster.local`, which is not listed. This step pulls `curlimages/curl` (`CURL_IMAGE` to override).

The namespace is deleted on exit unless `KEEP=1`. The files under `deploy/k8s` are not changed.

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
