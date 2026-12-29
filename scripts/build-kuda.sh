#!/bin/sh
# Build Eusocia and pure-Kuda prbot natively with Kuda 0.16.0 (zero Go, zero CGO).
# Standalone Kudanetes (k8d) now builds from github.com/odvcencio/kudanetes@v0.1.0.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
compiler=${KUDA:-kuda}
out=${1:-dist/eusocia}
outdir=$(dirname "$out")
prbot_out="$outdir/prbot"
mkdir -p "$outdir"
"$compiler" check --no-cache ./cmd/eusocia
"$compiler" build --no-cache -o "$out" ./cmd/eusocia
"$compiler" check --no-cache ./cmd/prbot
"$compiler" build --no-cache -o "$prbot_out" ./cmd/prbot
ls -lh "$out" "$prbot_out"
