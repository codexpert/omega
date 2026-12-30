#!/bin/sh
# Builds the files of a release: scripts/build.sh <version> <folder>
set -eu
version=$1
out=$2
cd "$(dirname "$0")/.."
mkdir -p "$out"
out=$(cd "$out" && pwd)
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
	os=${target%/*} arch=${target#*/}
	name=omega-$os-$arch
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/$name" ./cmd/omega
	gzip -9nf "$out/$name"
done
cd "$out"
if command -v sha256sum >/dev/null; then sha256sum omega-*.gz; else shasum -a 256 omega-*.gz; fi >checksums.txt
