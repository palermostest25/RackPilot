#!/usr/bin/env bash
set -euo pipefail
export CGO_ENABLED=0 GOARM=7
version=${VERSION:-dev}
[[ $version =~ ^[A-Za-z0-9.+-]+$ ]] || exit 2
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/out" "$tmp/agents"
build() {
  GOOS=$1 GOARCH=$2 go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$version" -o "$3" "./cmd/$4"
}
for os in linux windows darwin; do
  suffix=
  if [[ $os == windows ]]; then suffix=.exe; fi
  for arch in amd64 arm64; do
    build "$os" "$arch" "$tmp/agents/rackpilot-agent-$os-$arch$suffix" agent
  done
done
build linux arm "$tmp/agents/rackpilot-agent-linux-armv7" agent
cp "$tmp/agents/"* packaging/compose.sh "$tmp/out/"
for arch in amd64 arm64 armv7; do
  root="$tmp/linux-$arch"
  mkdir "$root"
  goarch=${arch/armv7/arm}
  build linux "$goarch" "$root/rackpilot" controller
  build linux "$goarch" "$root/rackpilot-nut-helper" nut-helper
  cp -r "$tmp/agents" packaging/{install,uninstall,update,compose}.sh "$root/"
  for file in LICENSE THIRD_PARTY_NOTICES.md; do
    if [[ -f $file ]]; then cp "$file" "$root/"; fi
  done
  echo "$arch" >"$root/ARCH"
  (
    cd "$root"
    find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum >../sums; mv ../sums SHA256SUMS
    tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -cf - . | gzip -n >"../out/rackpilot-linux-$arch.tar.gz"
  )
done
(cd "$tmp/out"; sha256sum -- * >SHA256SUMS)
mkdir -p dist
cp "$tmp/out/"* dist/
