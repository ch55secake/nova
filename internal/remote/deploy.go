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
	"regexp"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

//go:embed assets
var assets embed.FS

type Deployment struct {
	Platform string
	Digest   string
	Reused   bool
	Capacity worker.Capacity
}

var toolName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]*$`)

var platforms = map[string]string{"Darwin arm64": "darwin/arm64", "Linux x86_64": "linux/amd64"}

// ValidateRequirements checks the constraints known without an SSH probe.
func ValidateRequirements(req workspace.Requirements) error {
	supported := req.Platform == ""
	for _, platform := range platforms {
		supported = supported || platform == req.Platform
	}
	if !supported {
		return fmt.Errorf("unsupported required platform %q; use darwin/arm64 or linux/amd64", req.Platform)
	}
	for _, tool := range req.Tools {
		if !toolName.MatchString(tool) {
			return fmt.Errorf("invalid required tool %q; specify an executable name on the builder's PATH", tool)
		}
	}
	return nil
}

func (s SSH) checkRequirements(ctx context.Context, platform string) error {
	if err := ValidateRequirements(s.Requirements); err != nil {
		return err
	}
	if need := s.Requirements.Platform; need != "" && need != platform {
		return fmt.Errorf("%w: %s has platform %s, need %s", errUnavailable, s.Host, platform, need)
	}
	if s.boatNix {
		if platform != "linux/amd64" {
			return fmt.Errorf("%w: unsupported Boat Nix platform %s", errUnavailable, platform)
		}
		if err := s.Command(ctx, prepareNix).Run(); err != nil {
			s.failure(ctx, "Boat Nix setup")
			return fmt.Errorf("prepare Nix on %s: %w", s.Host, err)
		}
	}
	var checks []string
	for _, tool := range s.Requirements.Tools {
		checks = append(checks, "command -v "+tool+" >/dev/null")
	}
	if len(checks) > 0 {
		if err := s.Command(ctx, strings.Join(checks, " && ")).Run(); err != nil {
			s.failure(ctx, "required tools")
			return fmt.Errorf("%w: check %s on %s's PATH: %w", errUnavailable, strings.Join(s.Requirements.Tools, ", "), s.Host, err)
		}
	}
	return nil
}

func (s *SSH) deployCommand(ctx context.Context, argv []string) (Deployment, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	s.boatNix = s.NativeBoat && needsNix(argv, s.Requirements.Tools)
	d, err := s.Deploy(ctx)
	if s.admission != nil && errors.Is(err, errUnavailable) {
		s.admission.Status = string(worker.Unavailable)
	}
	return d, err
}

// Store only the stage. SSH and provider errors can contain sensitive data.
func (s SSH) failure(ctx context.Context, stage string) {
	if s.admission != nil && !errors.Is(ctx.Err(), context.Canceled) {
		s.admission.Failure = stage
	}
}

func (s *SSH) Deploy(ctx context.Context) (Deployment, error) {
	system, err := s.Detect(ctx)
	if err != nil {
		s.failure(ctx, "SSH platform probe")
		return Deployment{}, err
	}
	platform, ok := platforms[system]
	if !ok {
		return Deployment{}, fmt.Errorf("%w: unsupported builder platform %q", errUnavailable, system)
	}
	if err := s.checkRequirements(ctx, platform); err != nil {
		return Deployment{}, err
	}
	data, err := assets.ReadFile("assets/nova-worker-" + strings.ReplaceAll(platform, "/", "-"))
	if err != nil {
		return Deployment{}, fmt.Errorf("missing %s worker; rebuild Nova with make build: %w", platform, err)
	}
	d, err := s.deploy(ctx, platform, data)
	if err != nil {
		s.failure(ctx, "worker deployment")
	}
	return d, err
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
