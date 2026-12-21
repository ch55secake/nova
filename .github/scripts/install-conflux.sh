#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
version=1.0.8
archive="conflux_${version}_linux_amd64.tar.gz"
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v$version/$archive"
echo "7286350559c637abaa227b536fd7000076e01e88af0694d9c7173bcd3e9c1ee2  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
conflux-bin/conflux --version
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
