#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
version=1.0.9
archive="conflux_${version}_linux_amd64.tar.gz"
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v$version/$archive"
echo "40424b008004661ebdbeb3b4c80d48b7cc46562322f59c0cec51764d340e373a  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
conflux-bin/conflux --version
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
