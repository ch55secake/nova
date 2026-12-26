package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/workspace"
)

type SSH struct {
	Light          build.WorkspaceHint
	NativeBoat     bool
	boatNix        bool
	admission      *build.Admission
	VerifyArtifact func(*os.Root, string) error
	Shared         *config.SharedCache
	Affinity       func(context.Context, string, build.WorkspaceHint, string, build.WorkspaceHint) *build.Affinity
	Overflow       Overflow
	Storage        config.Storage
	Requirements   workspace.Requirements
	Host           string
	Multiplex      bool
	SSHConfig      string
	Routes         []string
	Stderr         io.Writer
	Batch          *Batch
	key            batchKey
	reuse          *session
}

// Race only the read-only platform probe. All subsequent SSH, Git and rsync
// calls use the winning alias, including when the logical builder is pinned.
func (s *SSH) Detect(ctx context.Context) (string, error) {
	hosts := append([]string{s.Host}, s.Routes...)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		host, system string
		err          error
	}
	results := make(chan result, len(hosts))
	start := func(host string) {
		go func() {
			var diag bytes.Buffer
			client := SSH{Host: host, SSHConfig: s.SSHConfig, Multiplex: s.Multiplex, Stderr: &diag}
			cmd := client.Command(ctx, "uname -sm")
			cmd.WaitDelay = time.Second
			out, err := cmd.Output()
			if err != nil {
				err = fmt.Errorf("detect platform on %s: %w", host, err)
				if msg := strings.TrimSpace(diag.String()); msg != "" {
					err = fmt.Errorf("%w: %s", err, msg)
				}
			}
			results <- result{host, strings.TrimSpace(string(out)), err}
		}()
	}
	start(hosts[0])
	next := 1
	var failures []error
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for len(failures) < len(hosts) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-results:
			if r.err == nil {
				s.Host, s.Routes = r.host, nil
				return r.system, nil
			}
			failures = append(failures, r.err)
		case <-timer.C:
		}
		if next < len(hosts) {
			start(hosts[next])
			next++
			timer.Reset(250 * time.Millisecond)
		}
	}
	return "", fmt.Errorf("%w: %w", errUnavailable, errors.Join(failures...))
}

// Git runs a shell and rsync has its own argument parser. Only use paths
// that pass unchanged through both, without OpenSSH token expansion.
var socketDir = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

func (s SSH) controlPath() string {
	if !s.Multiplex || s.SSHConfig != "" || os.Getenv("NOVA_SSH_MULTIPLEX") == "0" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || !socketDir.MatchString(home) {
		return ""
	}
	dir := filepath.Join(home, ".nova", "ssh")
	// %C includes the effective host, port, user and jump host. Also
	// distinguish aliases with different identities for the same account.
	alias := sha256.Sum256([]byte(s.Host))
	path := filepath.Join(dir, fmt.Sprintf("%x-%%C", alias[:6]))
	// Allow for the expanded 40-byte token and OpenSSH's temporary suffix.
	if len(path)-2+40+17 >= 104 || os.MkdirAll(dir, 0700) != nil {
		return ""
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return ""
	}
	return path
}

func (s SSH) sshArgs() []string {
	args := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5"}
	if s.SSHConfig != "" {
		args = append(args, "-F", s.SSHConfig)
	} else if path := s.controlPath(); path != "" {
		args = append(args, "-o", "ControlMaster=auto", "-o", "ControlPersist=30s", "-S", path)
	}
	return args
}

func (s SSH) Command(ctx context.Context, script string) *exec.Cmd {
	if s.boatNix {
		script = nixEnvironment + script
	}
	args := s.sshArgs()
	cmd := exec.CommandContext(ctx, "ssh", append(args, "--", s.Host, script)...)
	cmd.Stderr = s.Stderr
	return cmd
}
