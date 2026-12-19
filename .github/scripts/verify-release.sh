#!/usr/bin/env bash
set -euo pipefail

version=${RELEASE_TAG#v}
test -s contrib/providers/boat.py
cd dist
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for os in darwin linux; do
  for arch in amd64 arm64; do
    archive="nova_${version}_${os}_${arch}.tar.gz"
    shasum -a 256 "$archive" >> "$work/expected"
    tar -xOzf "$archive" nova > "$work/nova"
    metadata=$(go version -m "$work/nova")
    grep -Fq "GOOS=$os" <<< "$metadata"
    grep -Fq "GOARCH=$arch" <<< "$metadata"
    if [[ "$os/$arch" == "$(go env GOHOSTOS)/$(go env GOHOSTARCH)" ]]; then
      chmod +x "$work/nova"
      test "$("$work/nova" --version)" = "nova $version"
    fi
  done
done
diff -u <(sort "$work/expected") <(sort checksums.txt)
