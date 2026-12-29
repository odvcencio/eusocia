#!/bin/sh
# Build the native parser from the same grammar and tables as the Go frontend.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
kuda_root=$(CDPATH='' cd -- "${KUDA_ROOT:-../kuda}" && pwd)
compiler=${KUDA:-kuda}
if [ "$compiler" = kuda ] && ! command -v kuda >/dev/null && [ -x "$kuda_root/dist/kuda" ]; then
    compiler="$kuda_root/dist/kuda"
fi
if [ "$#" -gt 1 ]; then
    echo 'usage: scripts/build-kuda.sh [output]' >&2
    exit 2
fi
out=${1:-dist/eusocia-kuda}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/eusocia-kuda.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/src"
ln -s "$root/internal/kudamoney" "$tmp/kudamoney"
ln -s "$root/internal/kudaunits" "$tmp/kudaunits"
ln -s "$root/cmd/eusocia-kuda/kuda.toml" "$tmp/"
for file in "$root"/cmd/eusocia-kuda/src/*.kd "$kuda_root/kudac/gtsv3.kd" "$kuda_root/kudac/sexpr.kd"; do
    test -r "$file" || { echo "missing Kuda source $file" >&2; exit 1; }
    ln -s "$file" "$tmp/src/"
done

# Consume the checked-in grammar. The grammar tests verify the blob and EBNF
# against the grammar source independently of this native build.
"$compiler" build --no-cache -o "$tmp/kuda-grammar" "$kuda_root/cmd/kuda-grammar"
"$tmp/kuda-grammar" --self-test
"$tmp/kuda-grammar" --embed internal/parser/eusocia.bin >"$tmp/src/grammar.kd"

mkdir -p "$(dirname "$out")"
"$compiler" build --no-cache -o "$out" "$tmp/src"
