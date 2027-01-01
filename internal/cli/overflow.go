package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

func overflowReason(a config.Autoscaling, p *workspace.Project, req workspace.Requirements, outputs []string) string {
	switch {
	case !a.Enabled:
		return "disabled by user policy"
	case p.Autoscaling.Enabled != nil && !*p.Autoscaling.Enabled:
		return "disabled by project"
	case len(outputs) > 0:
		return "disabled by artifact retrieval"
	case req.Platform != "" && req.Platform != a.Platform:
		return "incompatible provider platform"
	}
	return ""
}

func autoOverflow(policy config.Policy, id int64, primary, alternate string, req workspace.Requirements) remote.Overflow {
	a := policy.Autoscaling
	if alternate != "" && alternate < primary {
		primary, alternate = alternate, primary
	}
	fleet := primary + "/" + alternate
	// Only a matching policy and fleet can contribute to a shared trigger.
	// In particular, observations never cause a paid start on another host.
	group := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s/%t/%d/%s",
		fleet, a.Provider, a.Platform, a.Observe, a.MinQueued, a.Pressure)))
	req.Platform = a.Platform
	return func(ctx context.Context, diag io.Writer, demand remote.Demand, reserve func(remote.Fallback) error) error {
		if id == 0 {
			return fmt.Errorf("no build history; staying on permanent builders")
		}
		if err := remote.ValidateRequirements(req); err != nil {
			return err
		}
		l := lease{policy: policy, provider: a.Provider}
		h, err := l.hooks(diag)
		if err != nil {
			return err
		}
		p := l.pool(h)
		store, err := history.Open()
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		q, err := store.Waiting(ctx, id, a.Provider, fleet)
		if err != nil {
			return err
		}
		started := time.Now()
		var creating time.Time
		var provision time.Duration
		outcome := "failed"
		defer func() {
			if ctx.Err() != nil && outcome != "won" {
				outcome = "withdrawn"
			}
			if err := q.Finish(outcome, provision); err != nil {
				_, _ = fmt.Fprintf(diag, "nova: record overflow: %v\n", err)
			}
		}()
		short, err := q.Short(ctx)
		if err != nil {
			return err
		}
		pressure, wait, err := a.Durations()
		if err != nil {
			return err
		}
		var prediction history.Prediction
		if !short && min(pressure, wait) > time.Second {
			prediction = q.Predict(ctx, a.Platform, started)
		}
		deferred := false
		reason := func() (string, error) {
			if time.Since(started) >= wait {
				return "max wait", nil
			}
			if deferred {
				return "", nil
			}
			_, sustained, err := q.Demand(ctx, a.MinQueued)
			if err != nil {
				return "", err
			}
			if a.Predictive && sustained >= time.Second && sustained < pressure && prediction.Earlier(time.Since(started)) {
				return "predictive", nil
			}
			if sustained < pressure {
				if demand == nil || a.MinQueued < 2 || demand(ctx, group, a.MinQueued, short) < pressure {
					return "", nil
				}
				if !short {
					return "shared pressure", nil
				}
			}
			if short {
				return "short job", nil
			}
			return "pressure", nil
		}
		// Recheck under the provider gate: another waiter may have created
		// a machine or won a permanent slot while we waited.
		retry := errors.New("pressure subsided")
		p.beforeCreate = func(ctx context.Context) error {
			why, err := reason()
			if err != nil {
				return err
			}
			if why == "" || why == "short job" {
				return retry
			}
			if err := q.Trigger(why); err != nil {
				return err
			}
			creating = time.Now()
			if err := q.Start(ctx, a.Daily, creating); err != nil {
				outcome = "limited"
				return err
			}
			_, _ = fmt.Fprintf(diag, "nova: %s; starting %s overflow\n", why, a.Provider)
			return nil
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			// A warm lease needs no pressure proof or extra round trip.
			_, statErr := os.Stat(filepath.Join(p.dir, "session.json"))
			warm := !a.Observe && statErr == nil
			var why string
			if !warm {
				why, err = reason()
				if err != nil {
					return err
				}
			}
			if why == "short job" {
				if err := q.Trigger(why); err != nil {
					return err
				}
				deferred = true
				why = ""
			}
			if a.Observe {
				if why != "" {
					if err := q.Trigger(why); err != nil {
						return err
					}
					outcome = "would start"
					_, _ = fmt.Fprintf(diag, "nova: %s; would request %s (observe only)\n", why, a.Provider)
					return nil
				}
			} else if why != "" || warm {
				err = p.withLease(ctx, func(b config.Builder, activate func() error) error {
					if !creating.IsZero() {
						provision = time.Since(creating)
					} else if err := q.Trigger("warm"); err != nil {
						return err
					}
					client := remote.SSH{Host: b.Host, NativeBoat: b.NativeBoat, SSHConfig: b.SSHConfig, Routes: b.Routes, Requirements: req, Stderr: diag}
					err := reserve(remote.Fallback{Name: "ephemeral:" + a.Provider, Client: client, Activate: activate})
					if err == nil {
						outcome = "won"
					}
					return err
				})
				if !errors.Is(err, retry) {
					return err
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(max(10*time.Millisecond, min(time.Second, pressure, wait))):
			}
		}
	}
}

func scaleStats(cmd *cobra.Command, f history.Filter) error {
	if f.Builder != "" || len(f.Argv) > 0 {
		return fmt.Errorf("--autoscaling supports --project, --since and --limit only")
	}
	if f.Limit < 1 {
		return fmt.Errorf("--limit must be positive")
	}
	s, err := history.Open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	stats, err := s.ScaleStats(f)
	if err != nil {
		return err
	}
	if len(stats) == 0 {
		cmd.Println("No matching autoscaling activity.")
	}
	d := output(cmd)
	for i, v := range stats {
		if i > 0 {
			cmd.Println()
		}
		d.field("Provider", d.heading(v.Provider))
		d.field("Queue", fmt.Sprintf("%d queued, %d short jobs deferred", v.Waits, v.Deferred))
		d.field("Triggers", fmt.Sprintf("%d queue pressure, %d maximum wait", v.Pressure, v.MaxWait))
		if v.Shared > 0 {
			d.field("Shared pressure", fmt.Sprintf("%d triggers involving other hosts", v.Shared))
		}
		d.field("Starts", fmt.Sprintf("%d attempted, %d failed, %d limited, %d simulated", v.Starts, v.Errors, v.Limited, v.Predicted))
		d.field("Overflow builds", fmt.Sprintf("%d (%d warm)", v.Wins, v.Reused))
		if v.Provision > 0 {
			d.field("Mean startup", duration(v.Provision))
		}
		if v.CloudQueue > 0 {
			d.field("Mean cloud queue", duration(v.CloudQueue))
		}
		if v.PermanentQueue > 0 {
			d.field("Mean permanent queue", duration(v.PermanentQueue))
		}
		if v.Forecasts > 0 {
			d.field("Predictive starts", fmt.Sprintf("%d from %d forecasts (%d won)", v.Early, v.Forecasts, v.EarlyWins))
			if v.Actual > 0 {
				d.field("Mean result time", fmt.Sprintf("predicted %s, measured %s", duration(v.Expected), duration(v.Actual)))
			}
		}
	}
	return nil
}
