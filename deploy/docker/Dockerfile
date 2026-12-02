# Static obs-srv and obs-cli, then a small runtime image with git.
# /vault is marked safe so git accepts a data directory owned by the host
# user. Compose often runs as that uid, which is not the image user.

# Match the go directive in go.mod. The official image sets GOTOOLCHAIN=local,
# so an older tag will not download the toolchain the module asks for.
# The builder runs on the build host's platform and cross-compiles, so a
# multi-arch build needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder

ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/obs-srv ./cmd/obs-srv \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/obs-cli ./cmd/obs-cli

FROM alpine:3.20

RUN apk add --no-cache git ca-certificates \
    && addgroup -g 10001 -S obs \
    && adduser -u 10001 -S -D -H -h /tmp -G obs obs \
    && git config --system --add safe.directory /vault \
    && mkdir -p /vault \
    && chown obs:obs /vault

# The StatefulSet mounts the root filesystem read-only. /tmp is the scratch
# emptyDir; git and the process must not need a home under /.
ENV HOME=/tmp
WORKDIR /tmp

COPY --from=builder /out/obs-srv /out/obs-cli /usr/local/bin/

USER obs

VOLUME /vault
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["obs-srv"]
CMD ["serve"]
