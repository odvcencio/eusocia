#!/usr/bin/env bash
# Build a release from a tagged checkout. Only the final archives and editor
# files under dist/<tag>/ are intended for publication.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0
tag="v$(sed -n 's/^const Version = "\(.*\)"/\1/p' version.go)"
test "$(git rev-parse HEAD)" = "$(git rev-parse "$tag^{commit}")"
test -z "$(git status --porcelain)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
stage="$tmp/$tag"
mkdir -p "$stage"
out="$PWD/dist/$tag"
cp internal/parser/eusocia.bin "$stage/grammar.bin"
cp grammar/highlights.scm "$stage/"
assets=(grammar.bin highlights.scm)
for target in linux_amd64 linux_arm64 darwin_arm64 darwin_amd64 windows_amd64; do
  os=${target%_*}
  arch=${target#*_}
  name=eusocia_${tag}_${target}
  binary=eusocia
  if [[ "$os" == windows ]]; then binary+=.exe; fi
  mkdir -p "$tmp/$name/examples"
  GOOS="$os" GOARCH="$arch" go build -buildvcs=true -trimpath -ldflags="-s -w" -o "$tmp/$name/$binary" ./cmd/eusocia
  cp LICENSE README.md "$tmp/$name/"
  cp examples/pipeline.eus "$tmp/$name/examples/"
  if [[ "$os" == windows ]]; then
    (cd "$tmp" && python3 -m zipfile -c "$stage/$name.zip" "$name")
    assets+=("$name.zip")
  else
    tar -C "$tmp" -czf "$stage/$name.tar.gz" "$name"
    assets+=("$name.tar.gz")
  fi
done
(cd "$stage" && sha256sum "${assets[@]}" > SHA256SUMS && sha256sum -c SHA256SUMS)
rm -rf "$out"
mv "$stage" "$out"
