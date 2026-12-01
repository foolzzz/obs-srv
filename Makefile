# Run every target from the repository root.
VERSION ?= dev

COMPOSE_FILE := deploy/compose/docker-compose.yaml
COMPOSE := docker compose -f $(COMPOSE_FILE)
HELPER_IMAGE := alpine:3.20
VAULT_OWNER := 10001:10001

.PHONY: all build test vet lint fmt-check docker compose-up compose-down k8s-render \
	vault-import vault-export vault-backup vault-archive vault-status

all: fmt-check vet lint test build

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-srv ./cmd/obs-srv
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-cli ./cmd/obs-cli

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

k8s-render:
	kubectl kustomize deploy/k8s/base
	kubectl kustomize deploy/k8s/overlays/ingress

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
	if docker volume inspect "$$vol" >/dev/null 2>&1; then \
		none=$$(docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) sh -c 'ls -A /vault | head -n 1'); \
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
		sh -c 'find /vault -mindepth 1 -maxdepth 1 -exec rm -rf {} +; cp -a "$$1/." /vault/; chown -R $(VAULT_OWNER) /vault' \
		sh "$$src"; \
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
		sh -c 'cp -a /vault/. /export/ && chown -R "$$1:$$2" /export' \
		sh "$$uid" "$$gid"; \
	echo "vault-export: wrote $$dest"

# vault-backup writes a git bundle of every ref in the volume.
# Default OUT is obs-srv-YYYY-MM-DD.bundle in the current directory.
vault-backup:
	@set -eu; \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).bundle"; fi; \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-backup: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	rm -f "$$tmp"; \
	echo "vault-backup: writing $$out from $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) \
		sh -c 'apk add --no-cache git >/dev/null && git -c safe.directory="*" -C /vault bundle create - --all' \
		> "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "vault-backup: wrote $$out"; \
	echo "restore: git clone $$out <dir> && make vault-import SRC=<dir>"

# vault-archive writes a gzip tar of the whole volume, including files git
# does not track (the inbox and generated zones), which the vault-backup
# bundle leaves out. Default OUT is obs-srv-YYYY-MM-DD.tar.gz.
vault-archive:
	@set -eu; \
	out="$(OUT)"; \
	if [ -z "$$out" ]; then out="obs-srv-$$(date +%Y-%m-%d).tar.gz"; fi; \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-archive: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	tmp="$$out.tmp"; \
	trap 'rm -f "$$tmp"' EXIT; \
	echo "vault-archive: writing $$out from $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) tar -C /vault -czf - . > "$$tmp"; \
	mv "$$tmp" "$$out"; \
	trap - EXIT; \
	echo "vault-archive: wrote $$out"; \
	echo "restore: mkdir <dir> && tar -C <dir> -xzf $$out && make vault-import SRC=<dir>"

# vault-status prints the volume size and the last three commits.
vault-status:
	@set -eu; \
	vol=$$($(COMPOSE) config --format json | python3 -c '$(volume_py)'); \
	if ! docker volume inspect "$$vol" >/dev/null 2>&1; then \
		echo "vault-status: volume $$vol does not exist" >&2; \
		exit 1; \
	fi; \
	echo "volume: $$vol"; \
	docker run --rm -v "$$vol":/vault:ro $(HELPER_IMAGE) \
		sh -c 'apk add --no-cache git >/dev/null && du -sh /vault && if git -c safe.directory="*" -C /vault rev-parse --is-inside-work-tree >/dev/null 2>&1; then git -c safe.directory="*" -C /vault log -3 --oneline; else echo "no commits"; fi'
