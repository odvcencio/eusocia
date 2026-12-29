#!/bin/sh
# Build Eusocia, standalone Kudanetes (k8d), and pure-Kuda prbot natively with Kuda 0.16.0.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
compiler=${KUDA:-kuda}
out=${1:-dist/eusocia}
outdir=$(dirname "$out")
k8d_out="$outdir/kudanetes"
prbot_out="$outdir/prbot"
mkdir -p "$outdir"
"$compiler" check --no-cache ./cmd/eusocia
"$compiler" build --no-cache -o "$out" ./cmd/eusocia
"$compiler" check --no-cache ./cmd/kudanetes
"$compiler" build --no-cache -o "$k8d_out" ./cmd/kudanetes
"$compiler" check --no-cache ./cmd/prbot
"$compiler" build --no-cache -o "$prbot_out" ./cmd/prbot
ls -lh "$out" "$k8d_out" "$prbot_out"
