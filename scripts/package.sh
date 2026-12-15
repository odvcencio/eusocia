#!/usr/bin/env bash
# Build a release from a tagged checkout. Only the final archives and editor
# files under dist/<tag>/ are intended for publication.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0
tag="v$(sed -n 's/^const Version = "\(.*\)"/\1/p' version.go)"
test "$(git rev-parse HEAD)" = "$(git rev-parse "$tag^{commit}")"
test -z "$(git status --porcelain)"
out="$PWD/dist/$tag"
mkdir -p "$out"
cp internal/parser/eusocia.bin "$out/grammar.bin"
cp grammar/highlights.scm "$out/"
assets=(grammar.bin highlights.scm)
for target in linux_amd64 linux_arm64 darwin_arm64 darwin_amd64 windows_amd64; do
  os=${target%_*}
  arch=${target#*_}
  name=eusocia_${tag}_${target}
  binary=eusocia
  if [[ "$os" == windows ]]; then binary+=.exe; fi
  mkdir -p "dist/$name"
  GOOS="$os" GOARCH="$arch" go build -buildvcs=true -trimpath -ldflags="-s -w" -o "dist/$name/$binary" ./cmd/eusocia
  cp LICENSE README.md examples/pipeline.eus "dist/$name/"
  if [[ "$os" == windows ]]; then
    (cd dist && python3 -m zipfile -c "$out/$name.zip" "$name")
    assets+=("$name.zip")
  else
    tar -C dist -czf "$out/$name.tar.gz" "$name"
    assets+=("$name.tar.gz")
  fi
done
(cd "$out" && sha256sum "${assets[@]}" > SHA256SUMS && sha256sum -c SHA256SUMS)
