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
	if err := waiter("one", "two")(ctx, io.Discard, noReserve); err != nil {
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
			done <- w(ctx, io.Discard, func(f remote.Fallback) error {
				if f.Client.Requirements.Platform != "linux/amd64" || f.Name != "ephemeral:test" {
					return fmt.Errorf("wrong overflow: %v", f.Name)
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
	// A single waiter may use idle capacity even after exhausting its budget.
	if err := waiter("one", "two")(ctx, io.Discard, func(f remote.Fallback) error {
		if f.Client.Host != host {
			t.Fatal("did not reuse existing lease")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.manage(ctx, "stop", io.Discard); err != nil {
		t.Fatal(err)
	}
	policy.Autoscaling.MaxWait = "10ms"
	if err := waiter("one", "two")(ctx, io.Discard, noReserve); err == nil || !strings.Contains(err.Error(), "budget") {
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
