#!/usr/bin/env bash
# Build the GNU/Hurd local Podman engine and conmon-hurd shim.
#
# The Go toolchain must be a Hurd-enabled GOROOT (GOOS=hurd/GOARCH=amd64)
# with external linking through the x86_64-gnu cross gcc. The cmd/podman
# build intentionally omits btrfs/overlay graph drivers (vfs is the Hurd
# storage driver) and uses the pure-Go openpgp image signature path.
#
# Usage: GOROOT=/path/to/hurd-go CC=/path/to/x86_64-gnu-gcc hack/hurd-build.sh
# Env: OUT (default /tmp/podman-hurd), GOCACHE
set -euo pipefail

: "${GOROOT:?set GOROOT to the Hurd Go toolchain}"
: "${CC:?set CC to the x86_64-gnu cross gcc}"
OUT="${OUT:-/tmp/podman-hurd}"
GOCACHE="${GOCACHE:-/tmp/gocache-hurd-podman}"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
mkdir -p "$OUT" "$GOCACHE"
export GOROOT GOOS=hurd GOARCH=amd64 CGO_ENABLED=1 CGO_LDFLAGS="-static" GOTOOLCHAIN=local GOCACHE CC

"$GOROOT/bin/go" build -C "$root" \
    -tags "exclude_graphdriver_btrfs exclude_graphdriver_overlay containers_image_openpgp" \
    -o "$OUT/podman" ./cmd/podman
"$GOROOT/bin/go" build -C "$root" -o "$OUT/conmon-hurd" ./cmd/conmon-hurd
install -m 0755 "$root/stuff/catatonit/catatonit" "$OUT/catatonit"
ls -l "$OUT/podman" "$OUT/conmon-hurd" "$OUT/catatonit"
