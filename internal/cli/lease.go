package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/config"
)

type lease struct {
	policy   config.Policy
	provider string
}

// The client supplies the lease ID so even a partial create can be torn down.
// Neither the workload nor the project supplies arguments to these hooks.
func (l lease) run(ctx context.Context, diag io.Writer, execute func(config.Builder) error) (result error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	id := "nova-" + strings.ToLower(rand.Text())
	provider := l.policy.Providers[l.provider]
	hook := func(ctx context.Context, argv []string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Args = append(cmd.Args, id)
		cmd.Dir = home
		cmd.Stderr = diag
		cmd.WaitDelay = 2 * time.Second
		return cmd
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		cmd := hook(cleanup, provider.Destroy)
		cmd.Stdout = diag
		if err := cmd.Run(); err != nil {
			err = fmt.Errorf("release %s lease %s: %w", l.provider, id, err)
			if result == nil {
				result = err
			} else {
				_, _ = fmt.Fprintf(diag, "nova: %v\n", err)
			}
		}
	}()
	create, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	out, err := hook(create, provider.Create).Output()
	if err != nil {
		return fmt.Errorf("create %s lease %s: %w", l.provider, id, err)
	}
	host := strings.TrimSpace(string(out))
	if err := l.policy.CheckHost(host); err != nil {
		return fmt.Errorf("provider %s: %w", l.provider, err)
	}
	return execute(config.Builder{Host: host, Routes: l.policy.Routes[host]})
}
