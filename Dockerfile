# syntax=docker/dockerfile:1
# fogping multi-arch image: linux/amd64, linux/arm64, linux/arm/v7
#
# Unlike json-ping, fogping needs mattn/go-sqlite3 (cgo), so it cannot cross-compile with CGO_ENABLED=0.
# tonistiigi/xx runs clang natively on the build host and links the target's musl: static output, no QEMU.

ARG GO_VERSION=1.27.5
ARG XX_VERSION=1.6.1

FROM --platform=$BUILDPLATFORM tonistiigi/xx:${XX_VERSION} AS xx

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
COPY --from=xx / /
RUN apk add --no-cache clang lld
ARG TARGETPLATFORM
# the target's C runtime and headers (needed to compile sqlite3.c)
RUN xx-apk add --no-cache musl-dev gcc

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

ARG VERSION=dev
ENV CGO_ENABLED=1
# -extldflags -static: fully static musl, the runtime layer needs no libc
# sqlite_omit_load_extension: dlopen means nothing in a static binary, and it silences a link warning
RUN xx-go build -trimpath -tags "timetzdata sqlite_omit_load_extension" \
      -ldflags="-s -w -X main.version=${VERSION} -linkmode external -extldflags -static" \
      -o /out/fogping . \
 && xx-verify --static /out/fogping

# busybox:musl, about 1MB: provides sh (entrypoint script) and wget (health check)
FROM busybox:1.37-musl

LABEL org.opencontainers.image.title="fogping" \
      org.opencontainers.image.description="SmokePing-like latency monitor: one binary, embedded SQLite, targets edited in the web UI" \
      org.opencontainers.image.source="https://github.com/githubflyideas/fogping" \
      org.opencontainers.image.licenses="Apache-2.0"

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/fogping /usr/local/bin/fogping
COPY --chmod=0755 docker/entrypoint.sh /usr/local/bin/docker-entrypoint

# fogping works from its working directory: the database is ./data/fogping.db, i.e. /data/data/fogping.db in the container
RUN mkdir -p /data/data && chown -R 65532:65532 /data
WORKDIR /data

ENV TZ=UTC
VOLUME /data
EXPOSE 8518

# Not root by default; with a bind mount, --user $(id -u):$(id -g) matches the host directory's owner.
# ICMP uses the unprivileged ping socket: Docker 20.10+ opens ping_group_range in the container netns, so no NET_RAW is needed.
USER 65532:65532

# /api/version needs no login, so the health check still works with user=/passwd= set
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
  CMD wget -q -O /dev/null http://127.0.0.1:8518/api/version || exit 1

# Arguments go to fogping unchanged, for example:
#   docker run ... githubflyideas/fogping --edit user=admin passwd=change-me
# Where the command line is hard to change (Docker Desktop, NAS, RouterOS), use environment variables:
#   FOGPING_EDIT=1  FOGPING_USER=admin  FOGPING_PASSWD=change-me  FOGPING_DAYS=30
ENTRYPOINT ["docker-entrypoint"]
CMD []
