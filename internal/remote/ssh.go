package remote

import (
	"context"
	"io"
	"os/exec"
)

type SSH struct {
	Host   string
	Stderr io.Writer
}

func (s SSH) Command(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "--", s.Host, script)
	cmd.Stderr = s.Stderr
	return cmd
}
