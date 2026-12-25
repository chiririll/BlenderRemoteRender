#!/usr/bin/env bash
set -e

binary=${1:-brr-server}
go build -trimpath -ldflags "-X main.version=$VERSION" -o "$binary" .
test "$("./$binary" --version)" = "$VERSION"
