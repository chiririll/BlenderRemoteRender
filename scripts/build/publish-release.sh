#!/usr/bin/env bash
set -e

gh release create "$TAG" --repo "$GITHUB_REPOSITORY" --verify-tag --generate-notes \
  dist/brr-server-linux-x64.tar.gz \
  dist/brr-server-linux-arm64.tar.gz \
  dist/brr-server-windows-x64.zip \
  dist/BRR_Client.zip
