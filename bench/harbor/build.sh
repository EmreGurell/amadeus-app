#!/usr/bin/env bash
# Linux binaries of `amadeus` for the Harbor adapter (amadeus_agent.py).
#
# CGO_ENABLED=0 on purpose: the binary runs inside arbitrary task images, so it
# has to be static. The sqlite driver (modernc.org/sqlite) is pure Go, which is
# what makes that possible; if a dependency ever needs cgo this build fails
# instead of falling back to a dynamically linked binary.
set -euo pipefail

cd "$(dirname "$0")/../.."
out="bench/harbor/dist"
mkdir -p "$out"

version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"

for arch in amd64 arm64; do
  echo "linux/${arch} -> ${out}/amadeus-linux-${arch}"
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go build -trimpath -ldflags "-s -w -X main.version=${version}" \
      -o "${out}/amadeus-linux-${arch}" ./cmd/amadeus
done

ls -l "${out}"
