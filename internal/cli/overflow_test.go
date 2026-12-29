package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/workspace"
)

func TestOverflowPolicy(t *testing.T) {
	p := testPool(t)
	s, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	policy := p.policy
	policy.Autoscaling = config.Autoscaling{Enabled: true, Provider: p.provider, Platform: "linux/amd64", Daily: 1, MinQueued: 2, Pressure: "20ms", MaxWait: "5s", Observe: true}
	waiter := func(first, second string) remote.Overflow {
		t.Helper()
		r := build.Run{Started: time.Now(), Status: build.Queued, Project: "app", Builder: first}
		if err := s.Save(&r); err != nil {
			t.Fatal(err)
		}
		return autoOverflow(policy, r.ID, first, second, workspace.Requirements{Tools: []string{"git"}})
	}
	stats := func() history.ScaleStats {
		t.Helper()
		v, err := s.ScaleStats(history.Filter{Limit: 30, Project: "app"})
		if err != nil || len(v) != 1 {
			t.Fatalf("%+v: %v", v, err)
		}
		return v[0]
	}
	noReserve := func(remote.Fallback) error { t.Fatal("unexpected reservation"); return nil }
	policy.Autoscaling.MaxWait = "20ms"
	if err := waiter("one", "two")(ctx, io.Discard, nil, noReserve); err != nil {
		t.Fatal(err)
	}
	if v := stats(); v.Predicted != 1 || v.MaxWait != 1 || v.Starts != 0 {
		t.Fatal(v)
	}
	if _, err := os.Stat(filepath.Join(p.home, "events")); !os.IsNotExist(err) {
		t.Fatal("observe mode invoked hooks")
	}
	policy.Autoscaling.Observe = false
	policy.Autoscaling.MaxWait = "5s"
	hosts := make(chan string, 2)
	release := make(chan struct{})
	done := make(chan error, 2)
	for _, w := range []remote.Overflow{waiter("one", "two"), waiter("two", "one")} {
		go func() {
			done <- w(ctx, io.Discard, nil, func(f remote.Fallback) error {
				if f.Client.Requirements.Platform != "linux/amd64" || f.Name != "ephemeral:test" {
					return fmt.Errorf("wrong overflow: %v", f.Name)
				}
				if err := f.Activate(); err != nil {
					return err
				}
				hosts <- f.Client.Host
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
					return nil
				}
			})
		}()
	}
	var host string
	for range 2 {
		select {
		case h := <-hosts:
			if host != "" && h != host {
				t.Fatal("duplicate creation")
			}
			host = h
		case err := <-done:
			t.Fatalf("unexpected early exit: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := p.manage(ctx, "stop", io.Discard); err == nil {
		t.Fatal("live overflow could be stopped")
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if v := stats(); v.Starts != 1 || v.Wins != 2 || v.Reused != 1 || v.Pressure != 1 || v.Provision == 0 {
		t.Fatal(v)
	}
	// A rejected warm VM must still expire, even if it is due for renewal.
	expires := time.Now().Add(time.Minute)
	if err := p.locked(ctx, func(s sessionState) error {
		s.Expires = expires
		return p.save(s)
	}); err != nil {
		t.Fatal(err)
	}
	if err := waiter("one", "two")(ctx, io.Discard, nil, func(remote.Fallback) error {
		return io.ErrUnexpectedEOF
	}); err != io.ErrUnexpectedEOF {
		t.Fatalf("failed admission: %v", err)
	}
	if err := p.locked(ctx, func(s sessionState) error {
		if !s.Expires.Equal(expires) {
			t.Fatal("failed reservation extended the lease")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A single waiter may use idle capacity even after exhausting its budget.
	if err := waiter("one", "two")(ctx, io.Discard, nil, func(f remote.Fallback) error {
		if f.Client.Host != host {
			t.Fatal("did not reuse existing lease")
		}
		if err := f.Activate(); err != nil {
			return err
		}
		return p.locked(ctx, func(s sessionState) error {
			if !s.Expires.After(expires) {
				t.Fatal("accepted reservation did not renew before execution")
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.manage(ctx, "stop", io.Discard); err != nil {
		t.Fatal(err)
	}
	policy.Autoscaling.MaxWait = "10ms"
	if err := waiter("one", "two")(ctx, io.Discard, nil, noReserve); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal(err)
	}
	if v := stats(); v.Limited != 1 || v.Starts != 1 || v.Wins != 3 {
		t.Fatal(v)
	}
	data, err := os.ReadFile(filepath.Join(p.home, "events"))
	if err != nil || strings.Count(string(data), "create ") != 1 {
		t.Fatalf("%s: %v", data, err)
	}
}

func TestSharedPressure(t *testing.T) {
	p := testPool(t)
	store, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	policy := p.policy
	policy.Autoscaling = config.Autoscaling{Enabled: true, Provider: p.provider, Platform: "linux/amd64",
		Daily: 1, MinQueued: 2, Pressure: "15s", MaxWait: "45s"}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	run := func(first, second string, demand remote.Demand, reserve func(remote.Fallback) error) error {
		t.Helper()
		r := build.Run{Started: time.Now(), Status: build.Queued, Builder: first}
		if err := store.Save(&r); err != nil {
			t.Fatal(err)
		}
		return autoOverflow(policy, r.ID, first, second, workspace.Requirements{})(ctx, io.Discard, demand, reserve)
	}
	noReserve := func(remote.Fallback) error { t.Fatal("unexpected reservation"); return nil }
	var observeGroup string
	policy.Autoscaling.Observe = true
	if err := run("one", "two", func(_ context.Context, group string, _ int, _ bool) time.Duration {
		observeGroup = group
		return 15 * time.Second
	}, noReserve); err != nil {
		t.Fatal(err)
	}
	policy.Autoscaling.Observe = false
	var liveGroup string
	polls := 0
	if err := run("two", "one", func(_ context.Context, group string, minimum int, short bool) time.Duration {
		polls++
		if group == "" || group == observeGroup || minimum != 2 || short {
			t.Fatal("wrong pressure scope")
		}
		liveGroup = group
		if polls == 2 {
			cancel() // demand disappears at the locked recheck
			return 0
		}
		return 15 * time.Second
	}, noReserve); err != context.Canceled || polls != 2 {
		t.Fatalf("recheck: %v, polls=%d", err, polls)
	}
	if _, err := os.Stat(filepath.Join(p.home, "events")); !os.IsNotExist(err) {
		t.Fatal("provider invoked for withdrawn or observe-only demand")
	}
	ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := run("one", "two", func(_ context.Context, group string, _ int, _ bool) time.Duration {
		if group != liveGroup {
			t.Fatal("reversed preference split the fleet")
		}
		return 15 * time.Second
	}, func(f remote.Fallback) error { return nil }); err != nil {
		t.Fatal(err)
	}
	stats, err := store.ScaleStats(history.Filter{Limit: 10})
	if err != nil || len(stats) != 1 || stats[0].Shared != 2 || stats[0].Predicted != 1 || stats[0].Starts != 1 || stats[0].Wins != 1 {
		t.Fatalf("shared pressure: %+v, %v", stats, err)
	}
}

// Model the same checkout waiting 30s on permanent capacity or spending
// 4s starting a VM. The clock in the provider race itself is real.
func predictiveFixture(t testing.TB) (config.Policy, *history.Store, func() build.Run) {
	t.Helper()
	p := testPool(t)
	s, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	policy := p.policy
	policy.Autoscaling = config.Autoscaling{Enabled: true, Provider: p.provider, Platform: "linux/amd64",
		Daily: 4, MinQueued: 1, Pressure: "3s", MaxWait: "8s", Predictive: true}
	job := func() build.Run {
		r := build.Run{Project: "app", Root: "/app", Dir: ".", Argv: []string{"make", "check"},
			Status: build.Queued, Started: time.Now(), Builder: "one", Platform: "linux/amd64"}
		if err := s.Save(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for i := range 6 {
		r := job()
		q, err := s.Waiting(t.Context(), r.ID, p.provider, "one/two")
		if err != nil {
			t.Fatal(err)
		}
		outcome := "withdrawn"
		var boot time.Duration
		r.Queue = 30 * time.Second
		if i%2 == 1 {
			outcome, boot = "won", 4*time.Second
			r.Builder, r.Queue = "ephemeral:test", boot
			if err := q.Start(t.Context(), 4, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if err := q.Finish(outcome, boot); err != nil {
			t.Fatal(err)
		}
		r.Status, r.Sync, r.Execution = "succeeded", time.Second, 10*time.Second
		r.Total = r.Queue + r.Sync + r.Execution
		if err := s.Save(&r); err != nil {
			t.Fatal(err)
		}
	}
	return policy, s, job
}

func TestPredictiveOverflow(t *testing.T) {
	policy, s, job := predictiveFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	for _, observe := range []bool{true, false} {
		policy.Autoscaling.Observe = observe
		r := job()
		used := false
		err := autoOverflow(policy, r.ID, "two", "one", workspace.Requirements{})(ctx, io.Discard, nil, func(remote.Fallback) error {
			used = true
			return nil
		})
		if err != nil || used == observe {
			t.Fatalf("observe=%t, used=%t: %v", observe, used, err)
		}
		r.Status, r.Total = "succeeded", 41*time.Second
		if used {
			r.Total = time.Since(r.Started) + 15*time.Second
		} else if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), "events")); !os.IsNotExist(err) {
			t.Fatal("observe mode invoked provider")
		}
		if err := s.Save(&r); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.ScaleStats(history.Filter{Limit: 20})
	if err != nil || len(stats) != 1 {
		t.Fatal(stats, err)
	}
	v := stats[0]
	if v.Forecasts != 2 || v.Predicted != 1 || v.Early != 1 || v.EarlyWins != 1 || v.Starts != 4 ||
		v.Expected < 27*time.Second || v.Expected > 29*time.Second || v.Actual < 27*time.Second || v.Actual > 29*time.Second {
		t.Fatalf("unexpected predictive results: %+v", v)
	}
}

func TestPredictiveEvidence(t *testing.T) {
	policy, s, job := predictiveFixture(t)
	check := func(fleet, platform string, now time.Time, elapsed time.Duration, want bool) {
		t.Helper()
		q, err := s.Waiting(t.Context(), job().ID, policy.Autoscaling.Provider, fleet)
		if err != nil {
			t.Fatal(err)
		}
		p := q.Predict(t.Context(), platform, now)
		if p.Earlier(elapsed) != want {
			t.Fatalf("fleet=%s platform=%s elapsed=%s forecast=%+v", fleet, platform, elapsed, p)
		}
	}
	now := time.Now()
	check("one/two", "linux/amd64", now, time.Second, true)
	check("one/two", "linux/amd64", now, 26*time.Second, false)
	check("one/two", "darwin/arm64", now, time.Second, false)
	check("one/three", "linux/amd64", now, time.Second, false)
	check("one/two", "linux/amd64", now.Add(15*24*time.Hour), time.Second, false)
}

func BenchmarkOverflowTrigger(b *testing.B) {
	for _, early := range []bool{false, true} {
		b.Run(fmt.Sprintf("predictive=%t", early), func(b *testing.B) {
			policy, _, job := predictiveFixture(b)
			policy.Autoscaling.Predictive = early
			policy.Autoscaling.Daily += b.N
			l := lease{policy: policy, provider: policy.Autoscaling.Provider}
			h, err := l.hooks(io.Discard)
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				b.StopTimer()
				r := job()
				b.StartTimer()
				if err := autoOverflow(policy, r.ID, "one", "two", workspace.Requirements{})(b.Context(), io.Discard, nil, func(remote.Fallback) error { return nil }); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := l.pool(h).manage(b.Context(), "stop", io.Discard); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
