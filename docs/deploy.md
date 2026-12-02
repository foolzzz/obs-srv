# Deploying obs-srv

obs-srv owns its data. The vault is not a directory shared with Obsidian or any other program. Locally it lives in a Docker named volume. On Kubernetes it lives in the PersistentVolumeClaim the StatefulSet creates. A native binary uses a directory you choose, which is not isolated.

Copy bundles off the machine that runs the service. A disk failure there takes the volume with it.

## Local Docker (default)

The compose file is `deploy/compose/docker-compose.yaml`, in the release archive as in the source tree. It pulls the published image `ghcr.io/foolzzz/obs-srv:$OBS_VERSION` (no build, no source needed); `OBS_IMAGE` replaces the whole image name, for example `obs-srv:local` after a local build. Release images are multi-arch (`linux/amd64`, `linux/arm64`); the tag `latest` points at the newest release that is not a prerelease, but pin a version for anything you keep. The project name is `obssrv`, so Compose does not claim a container that is already named `obs-srv`. The vault volume is `obs-srv-vault`; Docker names it `obssrv_obs-srv-vault`. Set `COMPOSE_PROJECT_NAME` to run a second stack; the volume and containers are prefixed with that name.

### From a release, step by step

Everything operational is `obs-srv`, `obs-cli`, `docker compose` and `curl`; no make and no source tree.

```bash
# 1. the release archive (README: Download the release) and its tag
export OBS_VERSION=vX.Y.Z
cd obs-srv_${OBS_VERSION#v}_<os>_<arch>

# 2. the config: a first API key, and the space "default"
out=$(obs-srv gen-token)
SHA=$(printf '%s\n' "$out" | awk '/^sha256:/ {print $2}')
mkdir -p deploy/compose/config
cat > deploy/compose/config/config.yaml <<EOF
spaces:
  - name: default
callers:
  - name: agent
    token_sha256: "$SHA"
allowed_hosts: [localhost, 127.0.0.1]
EOF
printf '%s\n' "$out"      # the API key is the "token:" line; keep it

# 3. start
docker compose -f deploy/compose/docker-compose.yaml up -d

# 4. an admin key, made where the config file is, then log in once
docker compose -f deploy/compose/docker-compose.yaml exec obs-srv obs-srv admin-key gen --name me
obs-cli admin login

# 5. spaces, keys, your notes
obs-cli admin space add recipes --description "Recipes and menus"
obs-cli admin key add --user alice --name laptop --space default --space recipes
obs-cli admin import --space default ~/my-vault

# 6. use it
obs-cli login           # the API key printed in step 2, or one made in step 5
obs-cli status
```

The server listens on `127.0.0.1:${OBS_PORT:-8080}` only. The config DIRECTORY is bind-mounted read-write at `/etc/obs-srv` (`deploy/compose/config`, holding `config.yaml`): the admin interface edits that file and keeps its history in a git repository in that directory. A single-file mount would not do, because an editor that saves by rename leaves the container looking at the old file. The process is the image user, uid 10001. A one-shot `vault-init` container chowns the volume and the config directory to `10001:10001` before `obs-srv` starts, because a new named volume is owned by root and the process must write both. On Linux this makes the directory, `config.yaml` (mode 0600, written that way by the server) and the `.git` directory inside it (mode 0700) owned by uid 10001, so your own user cannot read them. Use the admin interface, or reach the files as root:

```bash
sudoedit deploy/compose/config/config.yaml          # edit in place; zones (and allowed_hosts, if set) need a restart
sudo git -C deploy/compose/config log -p            # the history
sudo chown -R "$(id -u)" deploy/compose/config      # take the directory over (the next `up` chowns it back)
```

Create admin keys inside the container (as in step 4), never through sudo on the host: `obs-srv admin-key` refuses to run as a user other than the config file's owner, because root-owned files in that directory would stop the server from writing its config. On macOS Docker Desktop the file share maps ownership, so the host user may also run `obs-srv admin-key gen --name me --config deploy/compose/config/config.yaml`.

`docker compose -f deploy/compose/docker-compose.yaml down` stops and removes the containers and leaves the volume. Add `-v` to delete the volume and the vault with it. `OBS_CONFIG_DIR` overrides the config directory (absolute, or relative to the compose file). `OBS_READONLY` is passed through (default `false`). A stack from before the admin interface kept `deploy/compose/config.yaml`: move it with `mkdir -p deploy/compose/config && mv deploy/compose/config.yaml deploy/compose/config/`.

### Spaces and import

A space is a directory `/vault/<name>` in the volume with its own git repository and index. `obs-cli admin import --space NAME DIR` uploads a vault directory (hidden entries and `.git` included, no links) over the admin API and swaps it in as the content of the space, which must exist; the other spaces keep serving. Without `--force` the space must be empty (a new space is). With `--force` the old content is kept next to the space as `.NAME.replaced-<time>` and the command prints where; delete it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv rm -rf /vault/.NAME.replaced-<time>` when you no longer need it. The upload is extracted with strict checks: regular files and directories only; no absolute paths or `..`; no links of any kind; no duplicate paths; no `.git` component anywhere but at the very top, in any spelling git might read as one (`.GIT`, `git~1`, a trailing dot, invisible characters), because a repository nested in the vault is a way to make git run a program named in its config, so `obs-cli admin import` refuses such a directory before uploading and the server refuses it again; paths at most 64 directories deep; and caps on entries (the directories the extraction creates count) and bytes (`OBS_IMPORT_MAX_FILES`, `OBS_IMPORT_MAX_BYTES`, 200000 entries and 2 GiB by default; the compressed upload is capped too), extracted into a staging directory beside the space on the same volume. One import runs at a time per server (a second gets 409), and an upload that makes no progress for a minute is dropped. A top-level `.git` keeps its history and objects but its config, hooks and alternates are dropped (they can name programs to run); only how the repository is stored (`core.repositoryformatversion`, `extensions.objectformat`, `extensions.refstorage`) is carried over, so sha256 and reftable repositories stay readable (any other repository extension, such as a partial clone, is refused with 400), and stale `*.lock` files are removed. Everything git runs for the server also has `core.fsmonitor`, submodule recursion and hooks switched off. After the swap the repository is probed (HEAD resolves, status runs) and the old space is put back if it does not work. A space is empty for `import` without `--force` only if it has no commit or only the server's own initial one: a space whose notes were all deleted still has history and counts as content. A failure at any step leaves the old space intact and serving; a swap interrupted by a crash is repaired at the next start. A config without a `spaces:` list serves the vault directory itself as its single space and refuses imports; list the spaces first.

`obs-cli admin space list` shows each space's readiness, notes, size on disk and newest commit.

### Backup and restore

```bash
obs-cli admin backup  --space default      # obs-srv-default-YYYY-MM-DD.bundle: every ref of the space
obs-cli admin archive --space default      # obs-srv-default-YYYY-MM-DD.tar.gz: the whole space directory
```

Both are taken consistently: the server holds the space's write lock while it writes a snapshot to a temporary file (in `/tmp` of the container), releases the lock, then sends the file, so writers wait only for the snapshot and never for the download. The bundle is committed history only; API writes are committed immediately and edits made outside the API after `OBS_EXTERNAL_QUIET` (default 60s). It leaves out the zones git does not track (`inbox/`, `generated/`); the archive has everything, `.git` included. A bundle plus an archive is a complete backup, and the archive alone also restores everything. Copy them off the machine that runs the service; a disk failure there takes the volume with it. Each successful call is logged, counted (`obs_admin_requests_total{op="backup"|"archive"}`) and audited: an empty commit `space.backup <space>` / `space.archive <space>` (author the admin key, with the source address) goes into the config history, so `obs-cli admin audit` lists it, and if that record cannot be written the call fails before any data is sent. An admin credential can read every space this way. The snapshot is written to a private (0700) directory under `/tmp`, removed after the download and on every failure path; at most two run per space at once (429 beyond), and a download that stalls for 30 seconds is dropped. The config directory (`deploy/compose/config`) is not part of a space; copy it separately.

Restore by unpacking and importing:

```bash
git clone obs-srv-default-2026-12-01.bundle /tmp/restore                  # from a bundle
# or: mkdir /tmp/restore && tar -C /tmp/restore -xzf obs-srv-default-2026-12-01.tar.gz
obs-cli admin import --space default --force /tmp/restore
```

### Upgrade

Set the new tag and recreate the container. The volume is reused.

```bash
export OBS_VERSION=vX.Y.Z
docker compose -f deploy/compose/docker-compose.yaml pull
docker compose -f deploy/compose/docker-compose.yaml up -d
```

### Admin interface

The admin interface (spaces, users, API keys, import, backups) is a second listener on port 6066. The compose file sets `OBS_ADMIN_LISTEN=0.0.0.0:6066` with `OBS_ADMIN_ALLOW_PUBLISHED=true` inside the container and publishes it as `127.0.0.1:${OBS_ADMIN_PORT:-6066}:6066`: loopback of the host only, never all interfaces. Docker can only publish a port the process listens on from the container's own network, which is why the container listens on `0.0.0.0` (that needs the switch); the host side is what keeps it private. The binary's own default is `off`, and without `OBS_ADMIN_ALLOW_PUBLISHED` any non-loopback address makes the server refuse to start. If you set the switch, the server logs a warning. Publishing the port on all interfaces would expose the admin API to the network, leaving the admin credentials as the only protection: a 256-bit generated key, or an account password that only the limit on failed attempts (three in a minute from one address, then five minutes of 429 for failed attempts only) keeps from being guessed. The admin interface does not check the `Host` or `Origin` header: where it listens and the admin key are its protection.

A server with a fresh config (no admin key, no admin account, neither key in the file) creates the account `admin` at startup with a random initial password, written once to `initial-admin-password` next to the config file (mode 0600, never in the history, never logged; the log names the path). Read it with `docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /etc/obs-srv/initial-admin-password`; the first login must change it (at least 12 characters), and the file is deleted when it does. A failed-login block can be triggered by any local program or web page that reaches the port; admin keys and existing sessions keep working. `obs-srv admin-password reset --name admin` (inside the container, like `admin-key`) sets a new password when it is lost, and ends that account's sessions. Admin keys remain available for automation. `obs-cli admin login` saves the session token (12 hours) or key to `~/.config/obs-cli/.admin.key` and an `admin:` entry (address and key file) in the obs-cli config; `OBS_ADMIN_URL`, `OBS_ADMIN_KEY` and `OBS_ADMIN_KEY_FILE` override it, and `obs-cli admin logout` removes it. Plain http is only accepted to a loopback host; use https for anything else.

Every change is one commit in the config directory's own git repository (`git -C deploy/compose/config log -p`): author = the admin key's name, message = operation, target and source address. `obs-cli admin audit` lists them. The server also refuses to start with a config file inside a space directory, since the key hashes in it would be committed with the notes.

### Host bind mount

The compose file has a commented mount, `${OBS_VAULT_DIR_HOST}:/vault`. Using it shares that directory with every other program that can read it, and on macOS it is slow: Docker Desktop forwards writes through its file share, about 20x slower than the Linux filesystem of a named volume. If you switch to it, drop `vault-init`. That container would chown the host directory to uid 10001.

### macOS Docker Desktop

Prefer the named volume. At very high concurrency (32 parallel clients) Docker Desktop's port forwarding drops about 7% of connections. Those failures are in the forwarder, not in obs-srv. Agent workloads of 1 to 8 clients are fine.

## Kubernetes

The base manifests are a StatefulSet with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, `fsGroup: 10001`, a ClusterIP Service, and the config Secret. The Secret only seeds the config: an init container copies it to `/vault/.obs-srv/config.yaml` when that file does not exist, and the server runs with `OBS_CONFIG=/vault/.obs-srv/config.yaml`. The file lives on the volume, outside every space, so the admin interface can edit it and keep its history (a git repository in `/vault/.obs-srv`), and a pod restart keeps it. The base config lists the space `default` explicitly, stored in `/vault/default`. Applying them is described in the README. The volume is the claim created by `volumeClaimTemplates` (`vault` on pod `obs-srv-0`, so the claim is `vault-obs-srv-0`). It is not a host directory.

### From a release, step by step

The release archive (README: Download the release) carries `deploy/k8s`. You need `kubectl` and the release's `obs-cli` and `obs-srv`; there is no make and no source tree. The published image is used through the release overlay.

```bash
# 1. the config seed: a first API key and the space "default"
out=$(obs-srv gen-token); printf '%s\n' "$out"      # keep the "token:" line
$EDITOR deploy/k8s/base/config.yaml                  # paste the sha256, add obs-srv.<namespace>.svc to allowed_hosts
$EDITOR deploy/k8s/overlays/release/kustomization.yaml   # only in a source checkout: the overlay in a release archive already names that release

# 2. deploy (add -n <namespace> to every kubectl command if you use one)
kubectl apply -k deploy/k8s/overlays/release
kubectl rollout status statefulset/obs-srv

# 3. an admin key, made in the pod, then log in through a port-forward to the pod's loopback
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me
kubectl port-forward pod/obs-srv-0 6066 &            # or in another terminal
obs-cli admin login

# 4. keys, spaces, your notes
obs-cli admin key add --user alice --name laptop --space default
obs-cli admin import --space default ~/my-vault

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

`allowed_hosts` and `allowed_origins` are optional hardening. When `allowed_hosts` is set, the server compares the host name only (port and case ignored, no wildcards) and an unlisted name gets `403 host not allowed`, even with a valid token. Set `allowed_hosts` in `deploy/k8s/base/config.yaml` before the first apply. The Secret is only the seed, so on a running install edit the live file and restart the pod (`allowed_hosts` is read at startup; users, keys and spaces reload without a restart):

```bash
kubectl cp obs-srv-0:/vault/.obs-srv/config.yaml config.yaml
$EDITOR config.yaml
kubectl cp config.yaml obs-srv-0:/vault/.obs-srv/config.yaml
kubectl rollout restart statefulset/obs-srv
```

The next admin change records an edit made this way as a snapshot commit authored by `local`.

`/healthz` and `/readyz` skip the optional `Host` check. `/metrics` is not on the API port: it is served on `OBS_METRICS_LISTEN` (default `off`; compose sets `127.0.0.1:9464` inside the container and the StatefulSet `0.0.0.0:9464`).

### Admin interface

The admin interface listens on the pod's loopback, `127.0.0.1:6066` (`OBS_ADMIN_LISTEN` in the StatefulSet; no `OBS_ADMIN_ALLOW_PUBLISHED`). The Service and the ingress overlay do not carry that port. Create the first admin key in the pod, forward the port, and use a local `obs-cli`:

```bash
kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me      # printed once; add -n <namespace> if you use one
kubectl port-forward pod/obs-srv-0 6066                        # keep running in another terminal
obs-cli admin login                                            # http://127.0.0.1:6066 is the default
obs-cli admin backup --space default
```

A port-forward ends in the pod's own loopback, which is why it reaches a listener that no Service exposes. Keep it open only as long as you need it.

### Upgrading an existing cluster

An install from before the admin interface keeps its notes at the root of the claim (`/vault`, with its `.git`) and mounts the Secret at `/etc/obs-srv`. The new base keeps them in `/vault/default` next to the config directory, because the config file must not lie inside a space. Two things must be in place before the pod starts. The Secret needs a `spaces:` list that names a space `default` (the base `config.yaml` has it): the init container runs `obs-srv check-config` on the seed and fails with a clear message if the file is not valid, for example if it has `callers` and no `spaces`, which would put the config file inside the vault. Then move the data: the old deployment has no admin interface, so take the backup with `kubectl exec`, apply the new manifests, and import the backup into the space with the new release's `obs-cli`.

```bash
kubectl exec obs-srv-0 -- tar -C /vault -czf - . > before-upgrade.tar.gz     # old manifests still applied
kubectl apply -k deploy/k8s/overlays/release                                 # new manifests; the init container seeds the config
mkdir /tmp/restore && tar -C /tmp/restore -xzf before-upgrade.tar.gz
# then, with obs-cli admin logged in through a port-forward (see above):
obs-cli admin import --space default --force /tmp/restore
```

The old files stay at the claim root until you delete them.

### Fixing a config the pod cannot start with

If the init container fails on a config that is already on the volume (the pod sits in `Init:Error`), `kubectl cp` from the pod does not work because there is no running container. Fix the file through the recovery pod instead (`deploy/k8s/tools/recovery-pod.yaml`, which only mounts the claim; imports and backups do not need it):

```bash
image=$(kubectl get statefulset obs-srv -o jsonpath='{.spec.template.spec.containers[0].image}')
kubectl scale statefulset obs-srv --replicas=0 && kubectl wait --for=delete pod/obs-srv-0 --timeout=180s
sed "s|__IMAGE__|$image|" deploy/k8s/tools/recovery-pod.yaml | kubectl apply -f -
kubectl wait --for=condition=Ready pod/obs-srv-recovery --timeout=180s
kubectl cp obs-srv-recovery:/vault/.obs-srv/config.yaml config.yaml
$EDITOR config.yaml                     # add spaces: with a space named default, or whatever the init log says
kubectl cp config.yaml obs-srv-recovery:/vault/.obs-srv/config.yaml
kubectl delete pod obs-srv-recovery
kubectl scale statefulset obs-srv --replicas=1
```

Add `-n <namespace>` to each kubectl command if you use one. The init log (`kubectl logs obs-srv-0 -c seed-config`) shows what `obs-srv check-config` objects to.

### Import, backup and restore

They are the admin commands, through the port-forward to the pod's port 6066, exactly as on Docker (see [Spaces and import](#spaces-and-import) and [Backup and restore](#backup-and-restore) above for what they do and check):

```bash
kubectl port-forward pod/obs-srv-0 6066 &
obs-cli admin import --space default ~/my-vault           # empty space; --force replaces and keeps the old content
obs-cli admin backup  --space default
obs-cli admin archive --space default
```

On Kubernetes the previous content kept by `import --force` is a directory `/vault/.NAME.replaced-<time>` on the claim; remove it with `kubectl exec obs-srv-0 -- rm -rf /vault/.NAME.replaced-<time>` when you no longer need it. The staging directory for an upload is also on the claim, next to the space, so the claim needs room for the upload once more while it is imported. The config directory `/vault/.obs-srv` is not part of a space: copy it with `kubectl exec obs-srv-0 -- tar -C /vault/.obs-srv -czf - . > obs-srv-config.tar.gz`. A volume snapshot of the claim, taken outside this service, is the other option.

### Check it on a cluster

`make k8s-e2e` (developers; from a clone) runs `deploy/k8s/e2e.sh` against the cluster in `KUBECONFIG`. It needs the image `IMAGE` (default `obs-srv:e2e`) loaded on the nodes, plus `kubectl`, `docker`, `go`, `git`, and `curl`. With kind:

```bash
kind create cluster --name obs-srv-e2e
docker build -f deploy/docker/Dockerfile -t obs-srv:e2e .
kind load docker-image obs-srv:e2e --name obs-srv-e2e
make k8s-e2e
```

The script builds a temporary overlay (image `IMAGE`, a freshly generated token, the space `default`, no `allowed_hosts`) and applies it to namespace `obs-e2e` (`NS`). It checks:

- The pod becomes Ready and the claim binds, and the config was seeded onto the volume.
- A note can be written, read, and found by search through `kubectl port-forward` (local port 18181, or `PORT`), and the write is a git commit in the pod.
- The note and its history survive deleting the pod.
- The admin interface: an admin key created in the pod, a local `obs-cli admin login` through a port-forward to the pod's port 6066, `admin import` refusing a non-empty space without `--force` and importing `testdata/vault` with its `.git` and keeping the replaced content (the API note count matches the local count), the backup bundle cloning and the archive extracting, a user and key added with it, the new key working over the main port at once, an admin key refused on the main port and an API key refused on the admin interface, revoke giving 401 within 10 seconds, the audit listing it, `admin backup` and `admin archive` producing a bundle that clones and a tar.gz with `.git`, an unknown space giving an error and no file, the Service not carrying port 6066, and the config and its history surviving a pod restart without being re-seeded.
- A pod in the namespace gets 200 from `obs-srv`, `obs-srv.<namespace>.svc` and `obs-srv.<namespace>.svc.cluster.local` (no `allowed_hosts`). Rejection of an unlisted `Host` when the list is set is a Go test (`TestHostCheck`). This step pulls `curlimages/curl` (`CURL_IMAGE` to override).

The namespace is deleted on exit unless `KEEP=1`. The files under `deploy/k8s` are not changed.

## Native binary

The binary is not isolated from other programs. Point `OBS_VAULT_DIR` at a directory this process alone should write. Do not point it at a vault another application has open.

Use the `obs-srv` and `obs-cli` binaries from the release archive (README: Download the release). The config must list `spaces:` (as in `deploy/config.example.yaml`) so that spaces are directories under `OBS_VAULT_DIR`.

```bash
cp deploy/config.example.yaml /tmp/obs-srv-config.yaml
# replace the placeholder token hash; `obs-srv gen-token` prints a key and its hash
export OBS_VAULT_DIR=/tmp/obs-srv-vault
export OBS_CONFIG=/tmp/obs-srv-config.yaml
export OBS_LISTEN=127.0.0.1:8080
obs-srv gen-token
obs-srv serve
```

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. The client uses `OBS_URL` and `OBS_API_KEY` (or `obs-cli login`).

The admin interface is off by default. Set `OBS_ADMIN_LISTEN=127.0.0.1:6066` to turn it on, then `obs-srv admin-key gen --name me` creates an admin key (it edits the file `OBS_CONFIG` points at, or the one named with `--config`; the file must be writable and outside `OBS_VAULT_DIR`), and `obs-cli admin login` saves it.
