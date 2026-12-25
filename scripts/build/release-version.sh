#!/usr/bin/env bash
set -e

version="${TAG#v}"
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo 'Expected a release tag like v1.2.3 (or 1.2.3).' >&2
  exit 1
fi
printf 'number=%s\n' "$version" >> "$GITHUB_OUTPUT"
