#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
version=1.0.10
archive="conflux_${version}_linux_amd64.tar.gz"
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v$version/$archive"
echo "35187c2ea5ac9d65a5e307db630a8dcc255e43d1d5754fd29910ea5dc66b9275  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
conflux-bin/conflux --version
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
