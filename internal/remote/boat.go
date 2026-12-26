package remote

import "slices"

func needsNix(argv, tools []string) bool {
	isNix := func(name string) bool {
		switch name {
		case "nix", "nix-shell", "nix-build", "nix-env", "nix-store", "nix-instantiate":
			return true
		}
		return false
	}
	return len(argv) > 0 && isNix(argv[0]) || slices.ContainsFunc(tools, isNix)
}

// Non-interactive SSH does not source the user's profile. Keep this local to
// native Boat requests for Nix, including the tool probe and execution worker.
const nixEnvironment = `
export PATH="$PATH:$HOME/.nix-profile/bin"
export NIX_CONFIG="${NIX_CONFIG-}
extra-experimental-features = nix-command flakes"
`

// One installer per VM, even if the SSH client disconnects and another
// reservation arrives. Only the pinned, verified distribution runs as user.
const prepareNix = `
set -eu
umask 077
mkdir -p "$HOME/.nova"
exec 9>"$HOME/.nova/nix.lock"
flock -w 45 9
if ! command -v nix >/dev/null; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  archive=nix-2.34.1-x86_64-linux
  sha=92fc64a0740353215dec590508b9008cc8bd8e7c3d2b387a65da28146a78442f
  curl -qfsS --max-time 35 -o "$tmp/nix.tar.xz" "https://releases.nixos.org/nix/nix-2.34.1/$archive.tar.xz"
  echo "$sha  $tmp/nix.tar.xz" | sha256sum -c --status || { echo 'Boat Nix checksum mismatch' >&2; exit 1; }
  tar -xJf "$tmp/nix.tar.xz" -C "$tmp"
  if [ ! -e /nix ]; then sudo -n install -d -m 0755 -o "$(id -u)" /nix; fi
  "$tmp/$archive/install" --no-daemon --no-channel-add --no-modify-profile >"$tmp/log" 2>&1 || { tail -n 10 "$tmp/log" >&2; exit 1; }
fi
nix eval --offline --expr 1 >/dev/null
`
