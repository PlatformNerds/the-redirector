#!/usr/bin/env bash
#
# Builds the release archives and their checksums in dist/, which must not exist.
#
# Usage: ./scripts/build-dist.sh v1.0.0

set -euo pipefail
cd "$(dirname "$0")/.."

version="${1:?usage: build-dist.sh VERSION}"
build_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
stage=bin/dist

mkdir -p "$stage"
mkdir dist

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
    os="${target%/*}" arch="${target#*/}"
    name="the-redirector-$version-$os-$arch"
    echo "Building $name"
    mkdir -p "$stage/$name"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
        -ldflags="-s -w -X main.version=$version -X main.buildTime=$build_time" \
        -o "$stage/$name/" ./cmd/...
    cp LICENSE README.md CHANGELOG.md config.yaml "$stage/$name/"
    if [ "$os" = windows ]; then
        (cd "$stage" && zip -qr "../../dist/$name.zip" "$name")
    else
        tar -C "$stage" -czf "dist/$name.tar.gz" "$name"
    fi
done

cd dist
shasum -a 256 -- * > checksums.txt
