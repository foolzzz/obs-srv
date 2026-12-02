# Run every target from the repository root.
VERSION ?= dev

COMPOSE_FILE := deploy/compose/docker-compose.yaml
COMPOSE_BUILD_FILE := deploy/compose/docker-compose.build.yaml
# A local build: the release compose file plus the override that builds the
# image from this checkout (tagged OBS_IMAGE, default obs-srv:local).
COMPOSE_DEV := OBS_IMAGE=$${OBS_IMAGE:-obs-srv:local} docker compose -f $(COMPOSE_FILE) -f $(COMPOSE_BUILD_FILE)

# These targets are for developers: build, test, package, run a local build.
# Operating a deployment needs no make: use the released obs-srv and obs-cli
# binaries (README, docs/deploy.md).
.PHONY: all build dist test vet lint fmt-check docker compose-up compose-down k8s-render k8s-e2e

all: fmt-check vet lint test build

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-srv ./cmd/obs-srv
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/obs-cli ./cmd/obs-cli

# dist builds release archives for linux and darwin (amd64, arm64) into dist/.
# Usage: make dist VERSION=vX.Y.Z. Each archive holds one directory with
# obs-srv, obs-cli, README.md, LICENSE, skills/, docs/ and deploy/ (compose files,
# config example, Kubernetes manifests; not the Dockerfile or the build override),
# everything (the binaries too) built and copied from `git archive HEAD`, so
# untracked files never ship and the binaries match the archived files. The
# release overlay in the archive names this release's image tag. dist/SHA256SUMS lists their hashes.
DIST_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

dist:
	@set -eu; \
	case "$(VERSION)" in v[0-9]*) ;; *) echo "dist: VERSION must look like vX.Y.Z (got '$(VERSION)')" >&2; exit 1;; esac; \
	rm -rf dist; mkdir -p dist; \
	ver="$(VERSION)"; ver="$${ver#v}"; \
	src=$$(mktemp -d); trap 'rm -rf "$$src"' EXIT; \
	git archive HEAD | tar -x -C "$$src"; \
	for p in $(DIST_PLATFORMS); do \
		os="$${p%/*}"; arch="$${p#*/}"; \
		name="obs-srv_$${ver}_$${os}_$${arch}"; \
		echo "dist: $$name"; \
		mkdir -p "dist/$$name"; \
		for c in obs-srv obs-cli; do \
			(cd "$$src" && CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o "$(CURDIR)/dist/$$name/$$c" "./cmd/$$c"); \
		done; \
		for f in README.md LICENSE skills deploy docs; do cp -R "$$src/$$f" "dist/$$name/$$f"; done; \
		rm -rf "dist/$$name/deploy/docker" "dist/$$name/$(COMPOSE_BUILD_FILE)"; \
		sed "s|newTag: latest|newTag: $(VERSION)|" "$$src/deploy/k8s/overlays/release/kustomization.yaml" > "dist/$$name/deploy/k8s/overlays/release/kustomization.yaml"; \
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
	$(COMPOSE_DEV) up -d --build

compose-down:
	$(COMPOSE_DEV) down

k8s-render:
	kubectl kustomize deploy/k8s/base
	kubectl kustomize deploy/k8s/overlays/ingress
	kubectl kustomize deploy/k8s/overlays/storage-class
	kubectl kustomize deploy/k8s/overlays/release

# k8s-e2e deploys the base to the cluster KUBECONFIG points at and checks it.
# It needs a loaded image: IMAGE (default obs-srv:e2e) must already be on the
# nodes (for kind: docker build, then kind load docker-image).
k8s-e2e:
	bash deploy/k8s/e2e.sh
