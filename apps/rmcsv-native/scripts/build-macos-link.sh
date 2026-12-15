#!/bin/sh
set -eu
# Build the same non-interactive credential bridge as the notebook reader.
out=${1:?Expected an absolute output path}
arch=${2:-$(uname -m)}
case "$arch" in
    arm64) goarch=arm64 ;;
    x86_64) goarch=amd64 ;;
    *) echo "Unsupported Mac architecture" >&2; exit 1 ;;
esac
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
export MACOSX_DEPLOYMENT_TARGET=${MACOSX_DEPLOYMENT_TARGET:-14.0}
xcrun --sdk macosx swiftc -target "$arch-apple-macosx$MACOSX_DEPLOYMENT_TARGET" \
    -parse-as-library -O -static -emit-library -module-name RMCSVCredentials \
    macos/Credentials.swift -o "$stage/librmcsv_credentials.a"
runtime=$(dirname "$(xcrun --find swiftc)")/../lib/swift/macosx
export CGO_LDFLAGS="\"-L$stage\" \"-L$runtime\" -L/usr/lib/swift"
CGO_ENABLED=1 GOOS=darwin GOARCH="$goarch" go build -C ../../extensions/clipboard \
    -tags rmcsv_secure -mod=readonly -trimpath -ldflags="-s -w" -o "$out" ./cmd/rmcsv-link
