#!/bin/sh
# Build Eusocia and standalone Kudanetes (k8d) natively with Kuda 0.16.0 (zero Go, zero CGO).
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
compiler=${KUDA:-kuda}
out=${1:-dist/eusocia}
outdir=$(dirname "$out")
k8d_out="$outdir/kudanetes"
mkdir -p "$outdir"
"$compiler" check --no-cache ./cmd/eusocia
"$compiler" build --no-cache -o "$out" ./cmd/eusocia
"$compiler" check --no-cache ./cmd/kudanetes
"$compiler" build --no-cache -o "$k8d_out" ./cmd/kudanetes
ls -lh "$out" "$k8d_out"
