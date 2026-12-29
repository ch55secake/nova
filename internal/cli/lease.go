package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
	"github.com/ch55secake/nova/internal/config"
	"github.com/spf13/cobra"
)

type lease struct {
	policy   config.Policy
	provider string
}

type hooks struct {
	config.Provider
	home string
	ttl  time.Duration
	diag io.Writer
}

func (l lease) hooks(diag io.Writer) (hooks, error) {
	p, ok := l.policy.Providers[l.provider]
	if !ok {
		return hooks{}, fmt.Errorf("unknown provider %q; configure it in policy.toml", l.provider)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return hooks{}, err
	}
	if l.provider == "boat" && p.BoatClientID == "" {
		// A successful login opts an existing hook-based policy into the SDK.
		// Never fall back to a different account's CLI session on logout.
		if _, err := os.Stat(filepath.Join(home, ".nova", "providers", "boat", "native")); err == nil {
			p = config.NativeBoat(p.IdleTimeout)
		} else if !os.IsNotExist(err) {
			return hooks{}, err
		}
	}
	ttl, err := p.Lifetime()
	return hooks{p, home, ttl, diag}, err
}

func (h hooks) call(ctx context.Context, argv []string, id string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Args = append(cmd.Args, id)
	cmd.Dir = h.home
	cmd.Stderr = h.diag
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(cmd.Environ(), "NOVA_LEASE_TTL_SECONDS="+strconv.FormatInt(int64(h.ttl/time.Second), 10))
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return strings.TrimSpace(string(out)), err
}

func newLeaseID() string { return "nova-" + strings.ToLower(rand.Text()) }

func (p pool) saveLogin(ctx context.Context, tokens boat.Tokens) error {
	return p.locked(ctx, func(s sessionState) error {
		if err := p.boat().SaveLogin(ctx, s.ID, tokens); err != nil {
			return err
		}
		if p.provider == "boat" && p.BoatClientID == config.BoatClientID {
			return os.WriteFile(filepath.Join(p.dir, "native"), nil, 0600)
		}
		return nil
	})
}

func providersCommand(c *config.Config) *cobra.Command {
	group := &cobra.Command{Use: "providers", Aliases: []string{"provider"}, Short: "Manage reusable provider builders"}
	for _, action := range []string{"login", "logout"} {
		group.AddCommand(&cobra.Command{Use: action + " NAME", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			l := lease{policy: c.Policy, provider: args[0]}
			h, err := l.hooks(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if l.provider == "boat" && action == "login" && h.BoatClientID == "" {
				h.Provider = config.NativeBoat(h.IdleTimeout)
			}
			if h.BoatClientID == "" {
				return fmt.Errorf("configure boat_client_id in policy.toml for provider %s", l.provider)
			}
			p := l.pool(h)
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			b := p.boat()
			if action == "login" {
				// Do not hold the lease gate while the user is in the browser.
				tokens, err := b.Login(ctx, cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if err := p.saveLogin(ctx, tokens); err != nil {
					return fmt.Errorf("save Boat session: %w", err)
				}
				cmd.Printf("Signed in to %s\n", l.provider)
				return nil
			}
			return p.locked(ctx, func(s sessionState) error {
				if s.ID != "" {
					return fmt.Errorf("stop the lease first: nova providers stop %s", l.provider)
				}
				return b.Logout(ctx)
			})
		}})
	}
	for _, action := range []string{"status", "stop"} {
		use, validate := action+" NAME", cobra.ExactArgs(1)
		if action == "status" {
			use, validate = "status [NAME]", cobra.MaximumNArgs(1)
		}
		group.AddCommand(&cobra.Command{Use: use, Args: validate, RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				a := c.Policy.Autoscaling
				if !a.Enabled {
					return fmt.Errorf("autoscaling disabled; specify a provider name")
				}
				cmd.Printf("Autoscaling: %s, %d queued for %s or wait %s, %d starts/day, observe only: %t\n", a.Provider, a.MinQueued, a.Pressure, a.MaxWait, a.Daily, a.Observe)
				args = []string{a.Provider}
			}
			l := lease{policy: c.Policy, provider: args[0]}
			h, err := l.hooks(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if h.ttl == 0 {
				return fmt.Errorf("provider %s uses one-off leases", args[0])
			}
			return l.pool(h).manage(cmd.Context(), action, cmd.OutOrStdout())
		}})
	}
	return group
}

// The client supplies the lease ID so even a partial create can be torn down.
// Neither the workload nor the project supplies arguments to these hooks.
func (l lease) run(ctx context.Context, diag io.Writer, execute func(config.Builder) error) (result error) {
	h, err := l.hooks(diag)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.ttl > 0 {
		return l.pool(h).run(ctx, execute)
	}
	id := newLeaseID()
	defer func() {
		out, err := h.call(context.WithoutCancel(ctx), h.Destroy, id, 2*time.Minute)
		if out != "" {
			_, _ = fmt.Fprintln(diag, out)
		}
		if err != nil {
			err = fmt.Errorf("release %s lease %s: %w", l.provider, id, err)
			if result == nil {
				result = err
			} else {
				_, _ = fmt.Fprintf(diag, "nova: %v\n", err)
			}
		}
	}()
	host, err := h.call(ctx, h.Create, id, 10*time.Minute)
	if err != nil {
		return fmt.Errorf("create %s lease %s: %w", l.provider, id, err)
	}
	if err := l.policy.CheckHost(host); err != nil {
		return fmt.Errorf("provider %s: %w", l.provider, err)
	}
	return execute(config.Builder{Host: host, Routes: l.policy.Routes[host]})
}
