#!/bin/sh
# Build the five official probers into a probes/ tree for the release package:
#
#   scripts/build-probes.sh [OUTDIR]     (default: dist-probes)
#
# OUTDIR/probes/<name>/{manifest.json,probe} for dns, ldap, smtp, ssh and
# traceroute — the layout fogping loads by default. ldap (Go) and
# traceroute (Rust) are compiled static for the baseline x86-64 CPU
# (GOAMD64=v1; Rust target-cpu=x86-64, musl), the same baseline promise as
# the fogping binary itself; the release workflow runs both under
# qemu64 before publishing. The three script probers are copied as they
# are; they need python3, ruby and bash on the machine that runs them,
# and fogping says so in Settings -> Plugins when one is missing.
set -eu

out=${1:-dist-probes}
here=$(cd "$(dirname "$0")/.." && pwd)
dest="$out/probes"
case "$dest" in /*) ;; *) dest="$here/$dest" ;; esac

rm -rf "$dest"
mkdir -p "$dest"
for name in dns ldap smtp ssh traceroute; do
  mkdir -p "$dest/$name"
  install -m 0644 "$here/plugins/$name/manifest.json" "$dest/$name/manifest.json"
done
for name in dns smtp ssh; do
  install -m 0755 "$here/plugins/$name/probe" "$dest/$name/probe"
done

# ldap: pure Go, static, baseline amd64.
(cd "$here/plugins/ldap" && CGO_ENABLED=0 GOAMD64=v1 "${GO:-go}" build -trimpath -ldflags '-s -w' -o "$dest/ldap/probe" .)

# traceroute: Rust, musl static, baseline amd64.
(cd "$here/plugins/traceroute" && \
  RUSTFLAGS='-C target-cpu=x86-64' \
  CARGO_TARGET_X86_64_UNKNOWN_LINUX_MUSL_LINKER="${MUSL_CC:-musl-gcc}" \
  "${CARGO:-cargo}" build --release --locked --target x86_64-unknown-linux-musl)
install -m 0755 "$here/plugins/traceroute/target/x86_64-unknown-linux-musl/release/probe" "$dest/traceroute/probe"

echo "built $dest (dns ldap smtp ssh traceroute)"
