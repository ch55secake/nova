#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
version=1.0.15
archive="conflux_${version}_linux_amd64.tar.gz"
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v$version/$archive"
echo "40b6f2ac7965c09e69c37a9b9571f631850f3d0968153397e38a97c31a9876c1  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
conflux-bin/conflux --version
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
