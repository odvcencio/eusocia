#!/bin/sh
# Build Eusocia natively with Kuda 0.16.0 (zero Go, zero CGO).
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
compiler=${KUDA:-kuda}
out=${1:-dist/eusocia}
mkdir -p "$(dirname "$out")"
"$compiler" check --no-cache ./cmd/eusocia
"$compiler" build --no-cache -o "$out" ./cmd/eusocia
echo "built $out"
