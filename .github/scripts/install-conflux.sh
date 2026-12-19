#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
archive=conflux_1.0.0_linux_amd64.tar.gz
curl -fsSL --retry 3 -o "$archive" "https://github.com/ch55secake/conflux/releases/download/v1.0.0/$archive"
echo "28d1c0c5d601168d0d1bd7b0382d91871275966989b996dc8fcb17dfc48bdb66  $archive" | sha256sum -c -
mkdir -p conflux-bin
tar -xzf "$archive" -C conflux-bin conflux
echo "$RUNNER_TEMP/conflux-bin" >> "$GITHUB_PATH"
