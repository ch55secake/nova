package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/ch55secake/nova/internal/worker"
)

//go:embed assets
var assets embed.FS

type Deployment struct {
	Platform string
	Digest   string
	Reused   bool
	Capacity worker.Capacity
}

func (s SSH) Deploy(ctx context.Context) (Deployment, error) {
	out, err := s.Command(ctx, "uname -sm").Output()
	if err != nil {
		return Deployment{}, fmt.Errorf("detect platform on %s: %w", s.Host, err)
	}
	var platform string
	switch strings.TrimSpace(string(out)) {
	case "Darwin arm64":
		platform = "darwin/arm64"
	case "Linux x86_64":
		platform = "linux/amd64"
	default:
		return Deployment{}, fmt.Errorf("unsupported builder platform %q", strings.TrimSpace(string(out)))
	}
	data, err := assets.ReadFile("assets/nova-worker-" + strings.ReplaceAll(platform, "/", "-"))
	if err != nil {
		return Deployment{}, fmt.Errorf("missing %s worker; rebuild Nova with make build: %w", platform, err)
	}
	return s.deploy(ctx, platform, data)
}

// Only the locally computed hexadecimal digest is interpolated into shell code.
// Keep older workers intact so ongoing sessions survive client upgrades.
const setup = `
set -eu
dir="$HOME/.nova/workers/$digest"
worker="$dir/nova-worker"
verify() {
  if command -v sha256sum >/dev/null; then
    sum=$(sha256sum < "$1") || return 1
  else
    sum=$(shasum -a 256 < "$1") || return 1
  fi
  [ "${sum%% *}" = "$digest" ]
}
`

const cached = `
[ -x "$worker" ] && verify "$worker" || exit 42
exec "$worker"
`

const install = `
umask 077
mkdir -p "$dir"
tmp=$(mktemp "$dir/.upload.XXXXXXXX")
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
verify "$tmp" || { echo "worker checksum mismatch" >&2; exit 1; }
chmod 700 "$tmp"
mv -f "$tmp" "$worker"
exec "$worker"
`

func (s SSH) deploy(ctx context.Context, platform string, data []byte) (Deployment, error) {
	d := Deployment{Platform: platform, Digest: fmt.Sprintf("%x", sha256.Sum256(data)), Reused: true}
	prefix := "digest=" + d.Digest + "\n" + setup
	out, err := s.Command(ctx, prefix+cached).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 42 {
		d.Reused = false
		cmd := s.Command(ctx, prefix+install)
		cmd.Stdin = bytes.NewReader(data)
		out, err = cmd.Output()
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return Deployment{}, fmt.Errorf("start worker on %s: %w", s.Host, err)
	}
	var hello worker.Hello
	if err := json.Unmarshal(out, &hello); err != nil {
		return Deployment{}, fmt.Errorf("read worker greeting: %w", err)
	}
	if hello.Protocol != worker.Protocol || hello.Platform != platform {
		return Deployment{}, fmt.Errorf("unexpected worker protocol %d or platform %q", hello.Protocol, hello.Platform)
	}
	d.Capacity = hello.Capacity
	return d, nil
}
