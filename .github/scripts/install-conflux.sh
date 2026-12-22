#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
version=1.0.13
archive="conflux_${version}_linux_amd64.tar.gz"
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v$version/$archive"
echo "50e7bc6cb0a7e56fbda2f2e0394ccdb874e3d1da08424b51cae72e359d8d6e8d  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
conflux-bin/conflux --version
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
