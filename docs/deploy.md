# Deploying obs-srv

obs-srv owns its data. The vault is not a directory shared with Obsidian or any other program. Locally it lives in a Docker named volume. On Kubernetes it lives in the PersistentVolumeClaim the StatefulSet creates. A native binary uses a directory you choose, which is not isolated.

Copy bundles off the machine that runs the service. A disk failure there takes the volume with it.

## Local Docker (default)

The compose file is `deploy/compose/docker-compose.yaml`. The project name is `obssrv`, so Compose does not claim a container that is already named `obs-srv`. The vault volume in that file is `obs-srv-vault`. Docker names it `obssrv_obs-srv-vault`. Set `COMPOSE_PROJECT_NAME` to run a second stack; the volume and containers are prefixed with that name.

The server listens on `127.0.0.1:${OBS_PORT:-8080}` only. The config DIRECTORY is bind-mounted read-write at `/etc/obs-srv` (`deploy/compose/config`, holding `config.yaml`): the admin interface edits that file and keeps its history in a git repository in that directory. A single-file mount would not do, because an editor that saves by rename leaves the container looking at the old file. The process is the image user, uid 10001. A one-shot `vault-init` container chowns the volume and the config directory to `10001:10001` before `obs-srv` starts, because a new named volume is owned by root and the process must write both. On Linux this makes the directory, `config.yaml` (mode 0600, written that way by the server) and the `.git` directory inside it (mode 0700) owned by uid 10001, so your own user cannot read them. Use the admin interface, or reach the files as root:

```bash
sudoedit deploy/compose/config/config.yaml          # edit in place; allowed_hosts and zones need a restart
sudo git -C deploy/compose/config log -p            # the history
sudo chown -R "$(id -u)" deploy/compose/config      # take the directory over (the next `up` chowns it back)
```

Run `obs-srv admin-key` inside the container (`make admin-key`), never through sudo on the host: it refuses to run as a user other than the config file's owner, because root-owned files in that directory would stop the server from writing its config. On macOS Docker Desktop the file share maps ownership, so none of this is needed.

```bash
mkdir -p deploy/compose/config
cp deploy/config.example.yaml deploy/compose/config/config.yaml
# replace the placeholder token hash; generate a token and hash with:
#   docker run --rm obs-srv:local gen-token
# (the README has a copy-pasteable sequence that writes the file for you)
make compose-up
```

`make compose-down` stops and removes the containers. It leaves the volume in place. `docker compose -f deploy/compose/docker-compose.yaml down -v` deletes the volume and the vault with it.

`OBS_CONFIG_DIR` overrides the config directory (absolute, or relative to the compose file). A stack from before the admin interface kept `deploy/compose/config.yaml`: move it with `mkdir -p deploy/compose/config && mv deploy/compose/config.yaml deploy/compose/config/`. `OBS_IMAGE` overrides the image tag (default `obs-srv:local`). `OBS_READONLY` is passed through (default `false`).

### Data targets and spaces

Every `vault-*` and `k8s-vault-*` target takes `SPACE=<name>`. With it the target acts on `/vault/<name>`, one space, and `FORCE=1` replaces that subdirectory only. Without it the target acts on the volume root, which is what a single-vault install without a `spaces:` list uses. To bring a tree into a new space, import first, then register it: `make vault-import SRC=<dir> SPACE=recipes` creates `/vault/recipes`, chowns it and restarts the server, then `make admin ARGS="space add recipes --description ..."` serves it (an existing directory, with its `.git`, is used as it is). The config must already list spaces (`spaces:` in `config.yaml`).

`SPACE` must be a space name (`^[a-z0-9][a-z0-9-]{0,31}$`); anything else, such as `SPACE=..`, is refused before anything runs. Without `SPACE`, `vault-import`, `vault-backup`, `vault-archive` and their `k8s-` twins refuse to act on a volume that is in the multi-space layout (the root is not itself a git repository but holds directories that are, or `/vault/.obs-srv` exists), because they would treat every space as one vault; they tell you to name the space.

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

### Admin interface

The admin interface (spaces, users, API keys) is a second listener on `127.0.0.1:8081` inside the container (`OBS_ADMIN_LISTEN`; off by default in the binary, set by the compose file). Compose does not publish it, so it is reachable only from inside the container. `make admin` and `make admin-key` run the commands there:

```bash
make admin-key NAME=me                      # create an admin key; printed once
export OBS_ADMIN_KEY_FILE=~/.config/obs-cli/admin.key   # a file holding the key, mode 600
make admin ARGS="space list"
make admin ARGS="key add --user bot --name main --space default"
```

`make admin` reads the admin key from `OBS_ADMIN_KEY` or from the file `OBS_ADMIN_KEY_FILE` on the host and hands it to the container through the environment, not the command line. Without make, the same thing is `docker compose -f deploy/compose/docker-compose.yaml exec -T -e OBS_ADMIN_KEY obs-srv obs-cli admin key list`.

Every change is one commit in the config directory's own git repository (`git -C deploy/compose/config log -p`): author = the admin key's name, message = operation, target and source address. `make admin ARGS=audit` lists them. The server also refuses to start with a config file inside a space directory, since the key hashes in it would be committed with the notes.

### Host bind mount

The compose file has a commented mount, `${OBS_VAULT_DIR_HOST}:/vault`. Using it shares that directory with every other program that can read it, and on macOS it is slow: Docker Desktop forwards writes through its file share, about 20x slower than the Linux filesystem of a named volume. If you switch to it, drop `vault-init`. That container would chown the host directory to uid 10001.

### macOS Docker Desktop

Prefer the named volume. At very high concurrency (32 parallel clients) Docker Desktop's port forwarding drops about 7% of connections. Those failures are in the forwarder, not in obs-srv. Agent workloads of 1 to 8 clients are fine.

## Kubernetes

The base manifests are a StatefulSet with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, `fsGroup: 10001`, a ClusterIP Service, and the config Secret. The Secret only seeds the config: an init container copies it to `/vault/.obs-srv/config.yaml` when that file does not exist, and the server runs with `OBS_CONFIG=/vault/.obs-srv/config.yaml`. The file lives on the volume, outside every space, so the admin interface can edit it and keep its history (a git repository in `/vault/.obs-srv`), and a pod restart keeps it. The base config lists the space `default` explicitly, stored in `/vault/default`. Applying them is described in the README. The volume is the claim created by `volumeClaimTemplates` (`vault` on pod `obs-srv-0`, so the claim is `vault-obs-srv-0`). It is not a host directory.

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

An unlisted name gets `403 host not allowed`, even with a valid token. For a new install, add the names your clients use to `allowed_hosts` in `deploy/k8s/base/config.yaml` before the first apply. The Secret is only the seed, so changing it later does not change a volume that already has a config. On a running install, edit the live file and restart the pod (`allowed_hosts` is read at startup; users, keys and spaces reload without a restart):

```bash
kubectl cp obs-srv-0:/vault/.obs-srv/config.yaml config.yaml
$EDITOR config.yaml
kubectl cp config.yaml obs-srv-0:/vault/.obs-srv/config.yaml
kubectl rollout restart statefulset/obs-srv
```

The next admin change records an edit made this way as a snapshot commit authored by `local`.

`kubectl port-forward` clients use `localhost` or `127.0.0.1`, which the base config allows.

`/healthz` and `/readyz` skip the `Host` check. `/metrics` is not on the API port: it is served on `OBS_METRICS_LISTEN` (default `off`; compose sets `127.0.0.1:9464` inside the container and the StatefulSet `0.0.0.0:9464`). The probes in the StatefulSet send `Host: obs-srv` anyway.

### Admin interface

The admin interface listens on `127.0.0.1:8081` in the pod (`OBS_ADMIN_LISTEN`, set by the StatefulSet). The Service and the ingress overlay do not carry that port. Two ways in:

```bash
make k8s-admin-key NAME=me NS=obs                         # create an admin key; printed once
export OBS_ADMIN_KEY_FILE=~/.config/obs-cli/admin.key # a file holding the key, mode 600
make k8s-admin ARGS="key list" NS=obs                     # kubectl exec obs-srv-0 -- obs-cli admin key list
```

`make k8s-admin` sends the key over stdin to `sh -c 'OBS_ADMIN_KEY=$(cat) exec obs-cli admin ...'`, so it never shows in a process list. Or forward the pod's loopback and use a local `obs-cli`:

```bash
kubectl port-forward pod/obs-srv-0 8081:8081
OBS_ADMIN_URL=http://127.0.0.1:8081 OBS_ADMIN_KEY_FILE=... obs-cli admin key list
```

A port-forward ends in the pod's own loopback, which is why it reaches a listener that no Service exposes. Keep it to the time you need it.

### Upgrading an existing cluster

An install from before the admin interface keeps its notes at the root of the claim (`/vault`, with its `.git`) and mounts the Secret at `/etc/obs-srv`. The new base keeps them in `/vault/default` next to the config directory, because the config file must not lie inside a space. Two things must be in place before the pod starts. The Secret needs a `spaces:` list that names a space `default` (the base `config.yaml` has it): the init container runs `obs-srv check-config` on the seed and fails with a clear message if the file is not valid, for example if it has `callers` and no `spaces`, which would put the config file inside the vault. Then move the data with the targets in this file: back up first, apply the new manifests, then import the backup into the space.

```bash
make k8s-vault-backup OUT=before-upgrade.bundle NS=obs      # old manifests still applied
kubectl apply -k deploy/k8s/base -n obs                     # new manifests; the init container seeds the config
git clone before-upgrade.bundle /tmp/vault-restore
make k8s-vault-import SRC=/tmp/vault-restore SPACE=default FORCE=1 NS=obs
```

The old files stay at the claim root until you delete them.

If the init container fails on a config that is already on the volume (the pod sits in `Init:Error`), `kubectl cp` from the pod does not work because there is no running container. Fix the file through a helper pod instead:

```bash
image=$(kubectl get statefulset obs-srv -o jsonpath='{.spec.template.spec.containers[0].image}')
kubectl scale statefulset obs-srv --replicas=0 && kubectl wait --for=delete pod/obs-srv-0 --timeout=180s
sed "s|__IMAGE__|$image|" deploy/k8s/tools/import-pod.yaml | kubectl apply -f -
kubectl wait --for=condition=Ready pod/obs-srv-import --timeout=180s
kubectl cp obs-srv-import:/vault/.obs-srv/config.yaml config.yaml
$EDITOR config.yaml                     # add spaces: with a space named default, or whatever the init log says
kubectl cp config.yaml obs-srv-import:/vault/.obs-srv/config.yaml
kubectl delete pod obs-srv-import
kubectl scale statefulset obs-srv --replicas=1
```

Add `-n <namespace>` to each kubectl command if you use one. The init log (`kubectl logs obs-srv-0 -c seed-config`) shows what `obs-srv check-config` objects to.

### Import

`make k8s-vault-import SRC=<dir>` does a clean import while the server is stopped. `SPACE=<name>` targets the space `/vault/<name>` (use `SPACE=default` with the base config); without it the claim root is imported, and the config directory `/vault/.obs-srv` is left alone:

1. Scale the StatefulSet to 0 and wait for `obs-srv-0` to go away.
2. Start a helper pod from the same image (`deploy/k8s/tools/import-pod.yaml`: `sleep 3600`, uid, gid, and `fsGroup` 10001) that mounts the claim at `/vault`.
3. If the target directory (`/vault/<SPACE>`, or `/vault`) has any file, stop with an error unless `FORCE=1`. With `FORCE=1`, empty it first.
4. `kubectl cp <dir>/. obs-srv-import:<target>/`, so `.git` and other hidden entries are kept. The target compares the top-level entry count afterwards.
5. Delete the helper pod, scale back to 1, and wait until the pod is Ready.

If a step fails, the helper pod is deleted and the StatefulSet is scaled back to 1. With `FORCE=1`, a failure after the vault is emptied leaves it empty or partly copied. Restart from the same `SRC`.

```bash
make k8s-vault-import SRC=testdata/vault SPACE=default NS=obs
```

The helper pod runs the StatefulSet's image, so the image must be on the nodes. If `SRC` has a `.git` directory, the server uses that repository. If not, it initializes one on startup.

A fresh claim is empty only until the server first starts. After that it holds the server's own repository, so the first import onto a running install needs `FORCE=1`.

### Backup

`make k8s-vault-backup` writes a git bundle of every ref of one space (`SPACE=default` for the base config), taken from the running pod with `git bundle create - --all`. The default file is `obs-srv-YYYY-MM-DD.bundle` in the current directory. Set `OUT` to choose the path. The bundle is written on the machine where you run make.

```bash
make k8s-vault-backup OUT=obs-srv.bundle SPACE=default NS=obs
```

As with the Docker bundle, it holds committed history only. It leaves out the `inbox/` and `generated/` zones, which git does not track.

`make k8s-vault-archive` writes a gzip tar of the space (`SPACE`) or, without it, of the whole claim including the config directory `/vault/.obs-srv`, `.git` included (`obs-srv-YYYY-MM-DD.tar.gz`, or `OUT`). It reads the volume while the server runs. Use the bundle and the archive together for a complete backup, and copy both off the cluster. A volume snapshot of the claim is the other option, taken outside this service.

Restore by cloning the bundle (or extracting the archive) and importing it again:

```bash
git clone obs-srv.bundle /tmp/vault-restore
make k8s-vault-import SRC=/tmp/vault-restore SPACE=default FORCE=1 NS=obs
```

### Check it on a cluster

`make k8s-e2e` runs `deploy/k8s/e2e.sh` against the cluster in `KUBECONFIG`. It needs the image `IMAGE` (default `obs-srv:e2e`) loaded on the nodes, plus `kubectl`, `docker`, `go`, `git`, and `curl`. With kind:

```bash
kind create cluster --name obs-srv-e2e
docker build -f deploy/docker/Dockerfile -t obs-srv:e2e .
kind load docker-image obs-srv:e2e --name obs-srv-e2e
make k8s-e2e
```

The script builds a temporary overlay (image `IMAGE`, a freshly generated token, the space `default`, `obs-srv.<namespace>.svc` in `allowed_hosts`) and applies it to namespace `obs-e2e` (`NS`). It checks:

- The pod becomes Ready and the claim binds, and the config was seeded onto the volume.
- A note can be written, read, and found by search through `kubectl port-forward` (local port 18181, or `PORT`), and the write is a git commit in the pod.
- The note and its history survive deleting the pod.
- Import refuses a non-empty vault without `FORCE=1`, and `testdata/vault` imports with its `.git`; the API note count matches the local count.
- The backup bundle clones and the archive extracts.
- The admin interface: an admin key created in the pod, a user and key added through `make k8s-admin`, the new key working over the main port at once, an admin key refused on the main port and an API key refused on the admin interface, revoke giving 401 within 10 seconds, the audit listing it, the Service not carrying port 8081, and the config and its history surviving a pod restart without being re-seeded.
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

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. The client uses `OBS_URL` and `OBS_API_KEY` (or `obs-cli login`).

The admin interface listens on `127.0.0.1:8081` of the same machine once you set `OBS_ADMIN_LISTEN=127.0.0.1:8081` (it is off by default), so no container hop is needed: `./bin/obs-srv admin-key gen --name me` creates an admin key (it edits the file `OBS_CONFIG` points at, which must be writable and outside `OBS_VAULT_DIR`), and `OBS_ADMIN_KEY=<key> ./bin/obs-cli admin key list` uses it.
