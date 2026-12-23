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
# gcc and musl-dev are for the build host itself: Rust build scripts run there and link with cc.
RUN apk add --no-cache clang lld gcc musl-dev
ARG TARGETPLATFORM
# the target's C runtime and headers (needed to compile sqlite3.c)
RUN xx-apk add --no-cache musl-dev gcc

# The traceroute prober is Rust. rustup gives the musl std for the target;
# xx-clang links it against the target musl above, like the Go binary.
# amd64 stays at the baseline CPU (target-cpu=x86-64), as in the release
# package.
RUN apk add --no-cache rustup
RUN case "$TARGETPLATFORM" in \
      linux/amd64)  echo x86_64-unknown-linux-musl ;; \
      linux/arm64)  echo aarch64-unknown-linux-musl ;; \
      linux/arm/v7) echo armv7-unknown-linux-musleabihf ;; \
      *) echo "unsupported platform $TARGETPLATFORM" >&2; exit 1 ;; \
    esac > /tmp/rust-target \
 && rustup-init -y --profile minimal --default-toolchain stable \
      --target "$(cat /tmp/rust-target)" --no-modify-path
ENV PATH="/root/.cargo/bin:${PATH}"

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

# The five official probers, in the layout fogping loads by default.
# ldap (Go) and traceroute (Rust) are compiled for the target; the dns,
# smtp and ssh probers are scripts and the image has no python3, ruby or
# bash, so fogping marks them "missing runtime" in Settings -> Plugins
# and does not offer their types. That is deliberate: the image stays
# small, and the two compiled probers work.
RUN mkdir -p /out/probes/dns /out/probes/ldap /out/probes/smtp /out/probes/ssh /out/probes/traceroute \
 && for p in dns ldap smtp ssh traceroute; do \
      install -m 0644 "plugins/$p/manifest.json" "/out/probes/$p/manifest.json"; \
    done \
 && for p in dns smtp ssh; do install -m 0755 "plugins/$p/probe" "/out/probes/$p/probe"; done
RUN cd plugins/ldap \
 && if [ "$(xx-info arch)" = amd64 ]; then export GOAMD64=v1; fi \
 && CGO_ENABLED=0 xx-go build -trimpath -ldflags="-s -w" -o /out/probes/ldap/probe . \
 && xx-verify --static /out/probes/ldap/probe
RUN cd plugins/traceroute \
 && target="$(cat /tmp/rust-target)" \
 && if [ "$(xx-info arch)" = amd64 ]; then export RUSTFLAGS="-C target-cpu=x86-64"; fi \
 && export "CARGO_TARGET_$(echo "$target" | tr 'a-z-' 'A-Z_')_LINKER=xx-clang" \
 && cargo build --release --locked --target "$target" \
 && install -m 0755 "target/$target/release/probe" /out/probes/traceroute/probe \
 && xx-verify --static /out/probes/traceroute/probe

# The data directory is made here because the last stage must not RUN anything:
# it holds target binaries, which the build host cannot execute without QEMU.
RUN mkdir -p /out/data/data

# busybox:musl, about 1MB: provides sh (entrypoint script) and wget (health check)
FROM busybox:1.38-musl

LABEL org.opencontainers.image.title="fogping" \
      org.opencontainers.image.description="SmokePing-like latency monitor: one package, embedded SQLite, probe plugins in probes/, targets edited in the web UI" \
      org.opencontainers.image.source="https://github.com/githubflyideas/fogping" \
      org.opencontainers.image.licenses="Apache-2.0"

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/fogping /usr/local/bin/fogping
# The probers live outside /data (the volume would hide them there); the
# entrypoint links ./probes to this directory when /data has none of its
# own. Owned by root and not writable by others, as the loader requires.
COPY --from=build --chown=0:0 /out/probes /usr/local/share/fogping/probes
COPY --chmod=0755 docker/entrypoint.sh /usr/local/bin/docker-entrypoint

# fogping works from its working directory: the database is ./data/fogping.db, i.e. /data/data/fogping.db in the container
COPY --from=build --chown=65532:65532 /out/data /data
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
#   docker run ... fogping user=admin passwd=change-me
# Where the command line is hard to change (Docker Desktop, NAS, RouterOS), use environment variables:
#   FOGPING_USER=admin  FOGPING_PASSWD=change-me  FOGPING_DAYS=30
ENTRYPOINT ["docker-entrypoint"]
CMD []
