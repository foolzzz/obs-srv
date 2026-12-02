# Run every target from the repository root.
VERSION ?= dev

COMPOSE_FILE := deploy/compose/docker-compose.yaml
COMPOSE := docker compose -f $(COMPOSE_FILE)
HELPER_IMAGE := alpine:3.20
VAULT_OWNER := 10001:10001

# SPACE=<name> makes the vault-* and k8s-vault-* targets act on /vault/<name>,
# one space; without it they act on the volume root (a single-vault install).
VAULT_PATH = /vault$(if $(SPACE),/$(SPACE))

# SPACE is a path component of a command that can empty a directory, so it
# must look like a space name: SPACE=.. would otherwise mean the whole volume.
CHECK_SPACE = if [ -n "$(SPACE)" ] && ! printf '%s' "$(SPACE)" | grep -Eq '^[a-z0-9][a-z0-9-]{0,31}$$'; then echo "SPACE must be a space name (^[a-z0-9][a-z0-9-]{0,31}$$), got '$(SPACE)'" >&2; exit 1; fi

# MULTI_SH succeeds on a volume in the multi-space layout: the config
# directory /vault/.obs-srv exists, or the root is not a git repository but
# holds directories that are. Acting on the root of such a volume would treat
# every space as one vault, so the destructive and backup targets then insist
# on SPACE. $(1) is the target name; the guards need $$vol (docker) or a pod.
MULTI_SH = [ -d /vault/.obs-srv ] || { [ ! -d /vault/.git ] && ls -d /vault/*/.git >/dev/null 2>&1; }
GUARD_MSG = echo "$(1): this volume holds several spaces (or the config directory); say which one with SPACE=<name>" >&2; exit 1
GUARD_DOCKER = if [ -z "$(SPACE)" ] && docker volume inspect "$$vol" >/dev/null 2>&1 && docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) sh -c '$(MULTI_SH)'; then $(call GUARD_MSG,$(1)); fi
GUARD_K8S = if [ -z "$(SPACE)" ] && $(KUBECTL) exec $(2) -- sh -c '$(MULTI_SH)'; then $(call GUARD_MSG,$(1)); fi

.PHONY: all build dist test vet lint fmt-check docker compose-up compose-down k8s-render \
	admin admin-key k8s-admin k8s-admin-key \
	k8s-e2e k8s-vault-import k8s-vault-backup k8s-vault-archive \
	vault-import vault-export vault-backup vault-archive vault-status

all: fmt-check vet lint test build

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-srv ./cmd/obs-srv
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-cli ./cmd/obs-cli

# dist builds release archives for linux and darwin (amd64, arm64) into dist/.
# Usage: make dist VERSION=vX.Y.Z. Each archive holds one directory with
# obs-srv, obs-cli, README.md, LICENSE and skills/. dist/SHA256SUMS lists their hashes.
DIST_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

dist:
	@set -eu; \
	case "$(VERSION)" in v[0-9]*) ;; *) echo "dist: VERSION must look like vX.Y.Z (got '$(VERSION)')" >&2; exit 1;; esac; \
	rm -rf dist; mkdir -p dist; \
	ver="$(VERSION)"; ver="$${ver#v}"; \
	for p in $(DIST_PLATFORMS); do \
		os="$${p%/*}"; arch="$${p#*/}"; \
		name="obs-srv_$${ver}_$${os}_$${arch}"; \
		echo "dist: $$name"; \
		mkdir -p "dist/$$name"; \
		for c in obs-srv obs-cli; do \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o "dist/$$name/$$c" "./cmd/$$c"; \
		done; \
		cp README.md LICENSE "dist/$$name/"; \
		cp -R skills "dist/$$name/skills"; \
		tar -C dist -czf "dist/$$name.tar.gz" "$$name"; \
		rm -rf "dist/$$name"; \
	done; \
	cd dist; \
	if command -v sha256sum >/dev/null 2>&1; then sha256sum *.tar.gz > SHA256SUMS; else shasum -a 256 *.tar.gz > SHA256SUMS; fi; \
	cat SHA256SUMS

test:
	go test -race ./...

vet:
	go vet ./...

lint:
	staticcheck ./...

fmt-check:
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

docker:
	docker build -f deploy/docker/Dockerfile --build-arg VERSION=$(VERSION) -t "$${OBS_IMAGE:-obs-srv:local}" .

compose-up:
	$(COMPOSE) up -d --build

compose-down:
	$(COMPOSE) down

# The admin interface listens on the container's loopback only and is never
# published, so these targets run the commands inside the container.
#   make admin-key NAME=me [EXPIRES=90d|YYYY-MM-DD]   create an admin key (printed once)
#   make admin ARGS="key list"                        any `obs-cli admin` command
# `admin` reads the admin key from OBS_ADMIN_KEY, or from the file named by
# OBS_ADMIN_KEY_FILE. It reaches the container through the environment, not
# the command line, so it does not show in a process list.
admin-key:
	@set -eu; \
	if [ -z "$(NAME)" ]; then echo "admin-key: NAME is required (make admin-key NAME=me)" >&2; exit 1; fi; \
	$(COMPOSE) exec -T obs-srv obs-srv admin-key gen --name "$(NAME)" $(if $(EXPIRES),--expires "$(EXPIRES)")

admin:
	@set -eu; \
	if [ -z "$(ARGS)" ]; then echo 'admin: ARGS is required (make admin ARGS="key list")' >&2; exit 1; fi; \
	tok="$${OBS_ADMIN_KEY:-}"; \
	if [ -z "$$tok" ] && [ -n "$${OBS_ADMIN_KEY_FILE:-}" ]; then tok=$$(cat "$$OBS_ADMIN_KEY_FILE"); fi; \
	if [ -z "$$tok" ]; then echo "admin: set OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE to an admin key (make admin-key NAME=me creates one)" >&2; exit 1; fi; \
	OBS_ADMIN_KEY="$$tok" $(COMPOSE) exec -T -e OBS_ADMIN_KEY obs-srv obs-cli admin $(ARGS)

k8s-render:
	kubectl kustomize deploy/k8s/base
	kubectl kustomize deploy/k8s/overlays/ingress
	kubectl kustomize deploy/k8s/overlays/storage-class

# k8s-e2e deploys the base to the cluster KUBECONFIG points at and checks it.
# It needs a loaded image: IMAGE (default obs-srv:e2e) must already be on the
# nodes (for kind: docker build, then kind load docker-image).
k8s-e2e:
	bash deploy/k8s/e2e.sh

# Kubernetes data targets. NS is the namespace (default: the current context's).
# They use the StatefulSet obs-srv and its claim vault-obs-srv-0.
KUBECTL = kubectl $(if $(NS),-n $(NS))
K8S_IMPORT_POD := deploy/k8s/tools/import-pod.yaml

# SPACE=<name> makes the vault targets act on /vault/<name>, one space of the
# claim. Without it they act on the claim root, which holds every space and
# the config directory /vault/.obs-srv; the root-level import leaves that
# directory alone.
K8S_VAULT = $(VAULT_PATH)

# k8s-admin-key creates an admin key in the pod (printed once); k8s-admin runs
# an `obs-cli admin` command there. The admin key is read from OBS_ADMIN_KEY
# or OBS_ADMIN_KEY_FILE and travels over stdin, not the command line.
#   make k8s-admin-key NAME=me [EXPIRES=90d]
#   make k8s-admin ARGS="key list"
k8s-admin-key:
	@set -eu; \
	if [ -z "$(NAME)" ]; then echo "k8s-admin-key: NAME is required (make k8s-admin-key NAME=me)" >&2; exit 1; fi; \
	$(KUBECTL) exec obs-srv-0 -- obs-srv admin-key gen --name "$(NAME)" $(if $(EXPIRES),--expires "$(EXPIRES)")

k8s-admin:
	@set -eu; \
	if [ -z "$(ARGS)" ]; then echo 'k8s-admin: ARGS is required (make k8s-admin ARGS="key list")' >&2; exit 1; fi; \
	tok="$${OBS_ADMIN_KEY:-}"; \
	if [ -z "$$tok" ] && [ -n "$${OBS_ADMIN_KEY_FILE:-}" ]; then tok=$$(cat "$$OBS_ADMIN_KEY_FILE"); fi; \
	if [ -z "$$tok" ]; then echo "k8s-admin: set OBS_ADMIN_KEY or OBS_ADMIN_KEY_FILE to an admin key (make k8s-admin-key NAME=me creates one)" >&2; exit 1; fi; \
	printf '%s' "$$tok" | $(KUBECTL) exec -i obs-srv-0 -- sh -c 'OBS_ADMIN_KEY=$$(cat) exec obs-cli admin "$$@"' sh $(ARGS)

# k8s-vault-import stops the server (scale 0), copies SRC into the claim
# through a helper pod, then starts the server and waits until it is Ready.
# FORCE=1 replaces a claim that already has files.
k8s-vault-import:
	@set -eu; \
	$(CHECK_SPACE); \
	src="$(SRC)"; \
	if [ -z "$$src" ]; then \
		echo "k8s-vault-import: SRC is required (make k8s-vault-import SRC=<dir>)" >&2; \
		exit 1; \
	fi; \
	if [ ! -d "$$src" ]; then \
		echo "k8s-vault-import: SRC is not a directory: $$src" >&2; \
		exit 1; \
	fi; \
	src=$$(cd "$$src" && pwd); \
	image=$$($(KUBECTL) get statefulset obs-srv -o jsonpath='{.spec.template.spec.containers[0].image}'); \
	echo "k8s-vault-import: scaling obs-srv to 0"; \
	$(KUBECTL) scale statefulset obs-srv --replicas=0; \
	$(KUBECTL) wait --for=delete pod/obs-srv-0 --timeout=180s; \
	cleanup() { \
		$(KUBECTL) delete pod obs-srv-import --ignore-not-found --wait=true >/dev/null; \
		echo "k8s-vault-import: scaling obs-srv to 1"; \
		$(KUBECTL) scale statefulset obs-srv --replicas=1; \
	}; \
	trap cleanup EXIT; \
	sed "s|__IMAGE__|$$image|" $(K8S_IMPORT_POD) | $(KUBECTL) apply -f -; \
	$(KUBECTL) wait --for=condition=Ready pod/obs-srv-import --timeout=180s; \
	$(call GUARD_K8S,k8s-vault-import,obs-srv-import); \
	have=$$($(KUBECTL) exec obs-srv-import -- sh -c 'mkdir -p "$$1" && ls -A "$$1" | grep -v "^[.]obs-srv$$" | head -n 1' sh "$(K8S_VAULT)"); \
	if [ -n "$$have" ]; then \
		if [ "$(FORCE)" != "1" ]; then \
			echo "k8s-vault-import: the claim already has content; re-run with FORCE=1 to replace it" >&2; \
			exit 1; \
		fi; \
		echo "k8s-vault-import: emptying $(K8S_VAULT)"; \
		$(KUBECTL) exec obs-srv-import -- sh -c 'find "$$1" -mindepth 1 -maxdepth 1 ! -name .obs-srv -exec rm -rf {} +' sh "$(K8S_VAULT)"; \
	fi; \
	echo "k8s-vault-import: copying $$src"; \
	$(KUBECTL) cp "$$src/." "obs-srv-import:$(K8S_VAULT)/"; \
	want=$$(cd "$$src" && find . -mindepth 1 -maxdepth 1 | wc -l | tr -d ' '); \
	got=$$($(KUBECTL) exec obs-srv-import -- sh -c 'ls -A "$$1" | grep -v "^[.]obs-srv$$" | wc -l' sh "$(K8S_VAULT)" | tr -d ' '); \
	if [ "$$want" != "$$got" ]; then \
		echo "k8s-vault-import: top-level entries differ: $$want in SRC, $$got in $(K8S_VAULT)" >&2; \
		exit 1; \
	fi; \
	trap - EXIT; \
	cleanup; \
	echo "k8s-vault-import: waiting for obs-srv"; \
	$(KUBECTL) rollout status statefulset/obs-srv --timeout=300s; \
	echo "k8s-vault-import: ready"

# k8s-vault-backup writes a git bundle of every ref in the vault. Default OUT
# is obs-srv-YYYY-MM-DD.bundle in the current directory.
k8s-vault-backup:
	@set -eu; \
	$(CHECK_SPACE); \
	$(call GUARD_K8S,k8s-vault-backup,obs-srv-0); \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).bundle"; fi; \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	echo "k8s-vault-backup: writing $$out"; \
	$(KUBECTL) exec obs-srv-0 -- git -c 'safe.directory=*' -C $(K8S_VAULT) bundle create - --all > "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "k8s-vault-backup: wrote $$out"; \
	echo "restore: git clone $$out <dir> && make k8s-vault-import SRC=<dir> FORCE=1$(if $(SPACE), SPACE=$(SPACE))"

# k8s-vault-archive writes a gzip tar of the whole vault, including the
# files git does not track. Default OUT is obs-srv-YYYY-MM-DD.tar.gz.
k8s-vault-archive:
	@set -eu; \
	$(CHECK_SPACE); \
	$(call GUARD_K8S,k8s-vault-archive,obs-srv-0); \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).tar.gz"; fi; \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	echo "k8s-vault-archive: writing $$out"; \
	$(KUBECTL) exec obs-srv-0 -- tar -C $(K8S_VAULT) -czf - . > "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "k8s-vault-archive: wrote $$out"; \
	echo "restore: mkdir <dir> && tar -C <dir> -xzf $$out && make k8s-vault-import SRC=<dir> FORCE=1$(if $(SPACE), SPACE=$(SPACE))"

# Python one-liner: Docker name of the obs-srv-vault volume. Compose prefixes
# the project name. Kept out of $(shell) so it does not run for every target.
volume_py := import json,sys; c=json.load(sys.stdin); n=(c.get("volumes") or {}).get("obs-srv-vault") or {}; name=n.get("name") or ""; assert name, "volume name missing"; print(name)

# vault-import copies SRC into the volume, including .git and hidden
# directories, then starts obs-srv and waits until /readyz succeeds.
# FORCE=1 replaces a volume that already has files.
# A missing volume is created with `docker compose create` so it carries
# Compose labels. A volume created by `docker run -v` does not, and
# `docker compose down -v` then leaves it in place.
vault-import:
	@set -eu; \
	$(CHECK_SPACE); \
	src="$(SRC)"; \
	if [ -z "$$src" ]; then \
		echo "vault-import: SRC is required (make vault-import SRC=<dir>)" >&2; \
		exit 1; \
	fi; \
	if [ ! -d "$$src" ]; then \
		echo "vault-import: SRC is not a directory: $$src" >&2; \
		exit 1; \
	fi; \
	src=$$(cd "$$src" && pwd); \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	$(call GUARD_DOCKER,vault-import); \
	if docker volume inspect "$$vol" >/dev/null 2>&1; then \
		none=$$(docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) sh -c 'ls -A "$$1" 2>/dev/null | head -n 1' sh "$(VAULT_PATH)"); \
		if [ -n "$$none" ] && [ "$(FORCE)" != "1" ]; then \
			echo "vault-import: volume $$vol already has content; re-run with FORCE=1 to replace it" >&2; \
			exit 1; \
		fi; \
	else \
		echo "vault-import: creating volume $$vol"; \
		img="$${OBS_IMAGE:-obs-srv:local}"; \
		if ! docker image inspect "$$img" >/dev/null 2>&1; then \
			echo "vault-import: building $$img"; \
			$(COMPOSE) build; \
		fi; \
		$(COMPOSE) create; \
	fi; \
	echo "vault-import: stopping obs-srv"; \
	$(COMPOSE) stop obs-srv; \
	echo "vault-import: copying $$src into $$vol"; \
	docker run --rm \
		-v "$$vol":/vault \
		-v "$$src":"$$src":ro \
		$(HELPER_IMAGE) \
		sh -c 'mkdir -p "$$2" && find "$$2" -mindepth 1 -maxdepth 1 -exec rm -rf {} +; cp -a "$$1/." "$$2/"; chown -R $(VAULT_OWNER) "$$2"' \
		sh "$$src" "$(VAULT_PATH)"; \
	echo "vault-import: starting obs-srv"; \
	$(COMPOSE) up -d; \
	url="http://127.0.0.1:$${OBS_PORT:-8080}/readyz"; \
	echo "vault-import: waiting for $$url"; \
	i=0; \
	while [ "$$i" -lt 90 ]; do \
		if curl -fsS --max-time 2 "$$url" >/dev/null 2>&1; then \
			echo "vault-import: ready"; \
			exit 0; \
		fi; \
		cid=$$($(COMPOSE) ps -aq obs-srv 2>/dev/null || true); \
		if [ -n "$$cid" ]; then \
			st=$$(docker inspect -f '{{.State.Status}}' "$$cid" 2>/dev/null || true); \
			if [ "$$st" = "exited" ] || [ "$$st" = "dead" ]; then \
				echo "vault-import: obs-srv exited before ready" >&2; \
				$(COMPOSE) logs --tail=40 obs-srv >&2 || true; \
				exit 1; \
			fi; \
		fi; \
		i=$$((i + 1)); \
		sleep 1; \
	done; \
	echo "vault-import: timed out waiting for $$url" >&2; \
	$(COMPOSE) logs --tail=40 obs-srv >&2 || true; \
	exit 1

# vault-export copies the volume out to DEST. DEST must not already contain
# files. Copied files are owned by the user who runs make.
vault-export:
	@set -eu; \
	$(CHECK_SPACE); \
	dest="$(DEST)"; \
	if [ -z "$$dest" ]; then \
		echo "vault-export: DEST is required (make vault-export DEST=<dir>)" >&2; \
		exit 1; \
	fi; \
	if [ -e "$$dest" ]; then \
		if [ ! -d "$$dest" ]; then \
			echo "vault-export: DEST exists and is not a directory: $$dest" >&2; \
			exit 1; \
		fi; \
		if [ -n "$$(find "$$dest" -mindepth 1 -print -quit)" ]; then \
			echo "vault-export: DEST is not empty: $$dest" >&2; \
			exit 1; \
		fi; \
	else \
		mkdir -p "$$dest"; \
	fi; \
	dest=$$(cd "$$dest" && pwd); \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-export: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	uid=$$(id -u); gid=$$(id -g); \
	echo "vault-export: copying $$vol to $$dest"; \
	docker run --rm \
		-v "$$vol":/vault:ro \
		-v "$$dest":/export \
		$(HELPER_IMAGE) \
		sh -c 'cp -a "$$3/." /export/ && chown -R "$$1:$$2" /export' \
		sh "$$uid" "$$gid" "$(VAULT_PATH)"; \
	echo "vault-export: wrote $$dest"

# vault-backup writes a git bundle of every ref in the volume.
# Default OUT is obs-srv-YYYY-MM-DD.bundle in the current directory.
vault-backup:
	@set -eu; \
	$(CHECK_SPACE); \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).bundle"; fi; \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-backup: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	$(call GUARD_DOCKER,vault-backup); \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	rm -f "$$tmp"; \
	echo "vault-backup: writing $$out from $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) \
		sh -c 'apk add --no-cache git >/dev/null && git -c safe.directory="*" -C "$$1" bundle create - --all' sh "$(VAULT_PATH)" \
		> "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "vault-backup: wrote $$out"; \
	echo "restore: git clone $$out <dir> && make vault-import SRC=<dir>$(if $(SPACE), SPACE=$(SPACE))"

# vault-archive writes a gzip tar of the whole volume, including files git
# does not track (the inbox and generated zones), which the vault-backup
# bundle leaves out. Default OUT is obs-srv-YYYY-MM-DD.tar.gz.
vault-archive:
	@set -eu; \
	$(CHECK_SPACE); \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).tar.gz"; fi; \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-archive: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	$(call GUARD_DOCKER,vault-archive); \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	echo "vault-archive: writing $$out from $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) tar -C "$(VAULT_PATH)" -czf - . > "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "vault-archive: wrote $$out"; \
	echo "restore: mkdir <dir> && tar -C <dir> -xzf $$out && make vault-import SRC=<dir>$(if $(SPACE), SPACE=$(SPACE))"

# vault-status prints the volume size and the last three commits.
vault-status:
	@set -eu; \
	$(CHECK_SPACE); \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-status: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	echo "volume: $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) \
		sh -c 'apk add --no-cache git >/dev/null && du -sh "$$1" && if git -c safe.directory="*" -C "$$1" rev-parse --is-inside-work-tree >/dev/null 2>&1; then git -c safe.directory="*" -C "$$1" log -3 --oneline; else echo "no commits"; fi' sh "$(VAULT_PATH)"
