# obs-srv

obs-srv is a headless HTTP service for an Obsidian-compatible Markdown vault. It serves the vault over a JSON REST API and a streamable HTTP MCP endpoint, and ships the `obs-cli` client. Notes stay files in a git repository: the service indexes them, enforces zone write rules, and records API writes and settled out-of-band edits as commits.

## Quick start

Build the image from the repository root. It contains `obs-srv`, `obs-cli`, and git, and runs as uid/gid 10001.

```bash
docker build -f deploy/docker/Dockerfile -t obs-srv:local .
```

Generate a caller token. The command prints the bearer token and its SHA-256. The config file stores only the hash.

```bash
docker run --rm obs-srv:local gen-token
```

Copy the example and replace both `token_sha256` values:

```bash
cp deploy/config.example.yaml deploy/compose/config.yaml
```

Start the service. The vault is a Docker named volume, `obs-srv-vault`, mounted at `/vault`. It is not a host directory, so other programs do not share it. The port is published on the loopback interface only. An empty volume becomes a new vault. A volume that already contains a git repository is used as it is. A volume of files without a repository is initialized and those files become the first commit.

```bash
make compose-up
```

To load an existing tree (including `.git` and hidden directories) into an empty volume:

```bash
make vault-import SRC=testdata/vault
```

The compose file mounts `deploy/compose/config.yaml` read-only at `/etc/obs-srv/config.yaml` and passes `OBS_READONLY` (default `false`). Import, export, backup, and restore are described in [Deploying obs-srv](docs/deploy.md).

Check the service from the host. `OBS_URL` uses the published port, so the `Host` header is `127.0.0.1`, which the example config allows.

```bash
make build
OBS_URL="http://127.0.0.1:${OBS_PORT:-8080}" OBS_TOKEN='the-token-from-gen-token' ./bin/obs-cli status
```

Stop it with `make compose-down`. That leaves the volume in place.

## Kubernetes

The manifests set no namespace. They land in the namespace you pass to `kubectl`.

Edit `deploy/k8s/base/config.yaml` first: replace the placeholder hashes, and uncomment the `obs-srv.<namespace>.svc` names for the namespace you use. Then render or apply the base:

```bash
kubectl kustomize deploy/k8s/base
kubectl apply -k deploy/k8s/base
```

The base is a StatefulSet (`obs-srv`, one replica) with a 1Gi `ReadWriteOnce` volume mounted at `/vault`, a ClusterIP Service on port 8080, and Secret `obs-srv-config` generated from that file and mounted at `/etc/obs-srv`. Liveness is `/healthz`. Readiness is `/readyz`. The root filesystem is read-only. `/tmp` is an emptyDir. Requests are 100m CPU and 128Mi memory. Limits are 1 CPU and 512Mi.

The image is `obs-srv:latest` with `imagePullPolicy: IfNotPresent`. Load or push an image under that name, or edit the manifest, before the Pod can start.

The ingress overlay publishes `https://notes.example.com` and terminates TLS with Secret `obs-srv-tls` (a certificate for that host; the overlay does not create it). Before applying it, add `notes.example.com` to `allowed_hosts`. The base list does not include that host, and a `Host` header that is not listed is rejected.

Authentication failures are rate limited per client address (more than 10 in a minute blocks that address for a minute). Forwarded headers are ignored because clients can forge them, so behind an ingress every request appears to come from the ingress controller: repeated bad tokens from anyone briefly lock out all callers. Keep the ingress private (VPN or IP allow-list) if that matters for your setup.

```bash
kubectl kustomize deploy/k8s/overlays/ingress
kubectl apply -k deploy/k8s/overlays/ingress
```

Leave the overlay off to keep the Service inside the cluster.

Importing a tree into the claim, and taking a git bundle back out, are in [Deploying obs-srv](docs/deploy.md).

## Configuration

The process reads environment variables. Caller tokens, host checks, and zones come from the YAML file at `OBS_CONFIG`.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_VAULT_DIR` | Vault directory | `/vault` |
| `OBS_LISTEN` | Listen address | `0.0.0.0:8080` |
| `OBS_CONFIG` | YAML config path | `/etc/obs-srv/config.yaml` |
| `OBS_READONLY` | Read-only: index and read APIs only. Writes return 403. Out-of-band edits are not committed | `false` |
| `OBS_SCAN_INTERVAL` | How often the vault is scanned (`time.ParseDuration`, for example `2s`) | `2s` |
| `OBS_EXTERNAL_QUIET` | How long out-of-band edits must stay unchanged before they are committed | `60s` |

| YAML key | Meaning |
| --- | --- |
| `callers` | List of `{name, token_sha256}`. At least one caller. `token_sha256` is 64 hex characters, the SHA-256 of the bearer token |
| `allowed_hosts` | `Host` header allow-list. Each entry is a host or `host:port`. Empty means localhost names only |
| `allowed_origins` | `Origin` header allow-list. A request that sends any other `Origin` is rejected |
| `zones` | Optional zone rules: path prefix, write policy, whether the zone is in the default search. Omit to use the built-in zones |
| `max_read_bytes` | Cap on a single read response. Default 262144 (256 KiB) |
| `external_author` | Git author for commits of out-of-band edits. Default `external` |

The client reads `OBS_URL` (service base URL) and `OBS_TOKEN` (the bearer token, not the hash).

Compose interpolates these. Only `OBS_READONLY` is passed into the process. The vault is the named volume, not a host path.

| Variable | Meaning | Default |
| --- | --- | --- |
| `OBS_PORT` | Loopback port on the host | `8080` |
| `OBS_READONLY` | Passed through to the process | `false` |
| `OBS_CONFIG_FILE` | Host path of the config file, mounted read-only | `deploy/compose/config.yaml` |
| `OBS_IMAGE` | Image tag compose runs | `obs-srv:local` |

`/healthz` means the process is up. `/readyz` means the index is built and the last scan finished within 30 seconds. `/metrics` is Prometheus text.

The image runs `git config --system --add safe.directory /vault` so git accepts `/vault` when its owner is not the process uid. The named volume is chowned to uid 10001, which is the process uid. If you change `OBS_VAULT_DIR`, mark the new path safe as well.

## Make

From the repository root, `make all` runs `fmt-check`, `vet`, `lint` (`staticcheck`), `test` (`go test -race ./...`), and `build` (both binaries under `bin/`). Other targets: `docker` (image `obs-srv:local`), `compose-up`, `compose-down`, `k8s-render`, `vault-import` (`SRC`, optional `FORCE=1`), `vault-export` (`DEST`), `vault-backup` (optional `OUT`), `vault-status`.

## Further reading

- [Deploying obs-srv](docs/deploy.md): named volume, import and export, git-bundle backup and restore, upgrade, Kubernetes claim, native binary.
- [Development guide](docs/dev.md): layout, contracts, tests, and the PR checklist.
- [Design document](docs/2026-11-30-obs-srv-erd.md): full design.
- [Comparing with Obsidian](docs/compare.md#intentional-differences-from-obsidian): where obs-srv deliberately behaves differently.
