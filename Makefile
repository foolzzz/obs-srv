# Run every target from the repository root.
VERSION ?= dev

.PHONY: all build test vet lint fmt-check docker compose-up compose-down k8s-render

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
	docker build -f deploy/docker/Dockerfile --build-arg VERSION=$(VERSION) -t obs-srv:local .

compose-up:
	docker compose -f deploy/compose/docker-compose.yaml up -d --build

compose-down:
	docker compose -f deploy/compose/docker-compose.yaml down

k8s-render:
	kubectl kustomize deploy/k8s/base
	kubectl kustomize deploy/k8s/overlays/ingress
