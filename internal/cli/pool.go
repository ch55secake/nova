package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ch55secake/nova/internal/boatprovider"
	"github.com/ch55secake/nova/internal/config"
)

// One pool per local user and provider. The gate serializes lifecycle changes,
// not builds. Shared usage locks go away even if a client is killed.
type pool struct {
	lease
	hooks
	dir          string
	beforeCreate func(context.Context) error
}

type sessionState struct {
	ID      string
	Host    string
	Expires time.Time
}

func (l lease) pool(h hooks) pool {
	return pool{lease: l, hooks: h, dir: filepath.Join(h.home, ".nova", "providers", l.provider)}
}

func (p *pool) locked(ctx context.Context, fn func(sessionState) error) error {
	if err := os.MkdirAll(p.dir, 0700); err != nil {
		return err
	}
	gate, err := os.OpenFile(filepath.Join(p.dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = gate.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = syscall.Flock(int(gate.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	// Login may have migrated the hooks while this command waited for the gate.
	if p.provider == "boat" && p.BoatClientID == "" {
		h, err := p.lease.hooks(p.diag)
		if err != nil {
			return err
		}
		p.hooks = h
	}
	var state sessionState
	data, err := os.ReadFile(filepath.Join(p.dir, "session.json"))
	if err == nil {
		if err := json.Unmarshal(data, &state); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return fn(state)
}

func (p pool) save(s sessionState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	path := filepath.Join(p.dir, "session.json")
	if err := os.WriteFile(path+".new", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func (p pool) use(mode int) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(p.dir, "users"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (p pool) busy() (bool, error) {
	f, err := p.use(syscall.LOCK_EX)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

func (p pool) boat() boatprovider.Provider {
	return boatprovider.Provider{Name: p.provider, ClientID: p.BoatClientID, Home: p.home, TTL: p.ttl}
}

// Lifecycle operations run under the same cross-process gate as OAuth changes.
func (p pool) operation(ctx context.Context, action, id string, timeout time.Duration) (string, error) {
	if p.BoatClientID != "" {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return p.boat().Run(ctx, action, id)
	}
	commands := map[string][]string{"create": p.Create, "check": p.Check, "renew": p.Renew, "destroy": p.Destroy}
	out, err := p.call(ctx, commands[action], id, timeout)
	if exit, ok := errors.AsType[*exec.ExitError](err); action == "check" && ok && exit.ExitCode() == 3 {
		return "", errLeaseGone
	}
	return out, err
}

var errLeaseGone = errors.New("provider lease expired")

func (p pool) remove(ctx context.Context, s sessionState) error {
	if _, err := p.operation(ctx, "destroy", s.ID, 2*time.Minute); err != nil {
		return fmt.Errorf("destroy %s lease %s: %w", p.provider, s.ID, err)
	}
	return os.Remove(filepath.Join(p.dir, "session.json"))
}

func (p pool) renew(ctx context.Context, s sessionState) error {
	if _, err := p.operation(ctx, "renew", s.ID, min(p.ttl/4, 2*time.Minute)); err != nil {
		return fmt.Errorf("renew %s lease %s: %w", p.provider, s.ID, err)
	}
	s.Expires = time.Now().Add(p.ttl)
	return p.save(s)
}

// Exit 3 is an authoritative "gone". Never consume another start on an
// authentication failure, connectivity issue or ambiguous provider error.
func (p pool) alive(ctx context.Context, s sessionState) (bool, error) {
	if s.Host == "" {
		return false, nil
	}
	if err := p.policy.CheckHost(s.Host); err != nil {
		return false, err
	}
	_, err := p.operation(ctx, "check", s.ID, 2*time.Minute)
	if errors.Is(err, boatprovider.ErrGone) || errors.Is(err, errLeaseGone) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check %s lease %s: %w", p.provider, s.ID, err)
	}
	return true, nil
}

func (p pool) acquire(ctx context.Context, s sessionState) (sessionState, error) {
	if s.ID != "" {
		busy, err := p.busy()
		if err != nil {
			return s, err
		}
		ok := busy
		if busy {
			err = p.policy.CheckHost(s.Host)
		} else {
			ok, err = p.alive(ctx, s)
		}
		if err != nil {
			return s, err
		}
		if ok {
			return s, nil
		}
		if err := p.remove(ctx, s); err != nil {
			return s, err
		}
	}
	if p.beforeCreate != nil {
		if err := p.beforeCreate(ctx); err != nil {
			return s, err
		}
	}
	// Persist before create. If interrupted, the next client will dispose of
	// this incomplete lease by its original ID before creating a replacement.
	s = sessionState{ID: newLeaseID()}
	if err := p.save(s); err != nil {
		return s, err
	}
	host, err := p.operation(ctx, "create", s.ID, 10*time.Minute)
	if err == nil {
		err = p.policy.CheckHost(host)
	}
	if err == nil {
		s.Host, s.Expires = host, time.Now().Add(p.ttl)
		err = p.save(s)
	}
	if err != nil {
		return s, errors.Join(fmt.Errorf("create %s lease %s: %w", p.provider, s.ID, err), p.remove(context.WithoutCancel(ctx), s))
	}
	return s, nil
}

func (p pool) run(ctx context.Context, execute func(config.Builder) error) error {
	return p.withLease(ctx, func(b config.Builder, activate func() error) error {
		if err := activate(); err != nil {
			return err
		}
		return execute(b)
	})
}

func (p pool) renewIfNeeded(ctx context.Context, id string) error {
	return p.locked(ctx, func(current sessionState) error {
		if current.ID == id && time.Until(current.Expires) <= p.ttl/2 {
			return p.renew(ctx, current)
		}
		return nil
	})
}

func (p pool) heartbeat(ctx context.Context, id string, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(p.ttl / 4)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.renewIfNeeded(ctx, id); err != nil && ctx.Err() == nil {
				_, _ = fmt.Fprintln(p.diag, err)
			}
		}
	}
}

// Hold the shared usage lock throughout admission, but only start renewing
// once the caller has a usable builder. A bad tool must not keep a VM alive.
func (p pool) withLease(ctx context.Context, execute func(config.Builder, func() error) error) (result error) {
	var s sessionState
	var use *os.File
	err := p.locked(ctx, func(current sessionState) error {
		var err error
		s, err = p.acquire(ctx, current)
		if err != nil {
			return err
		}
		use, err = p.use(syscall.LOCK_SH)
		return err
	})
	if err != nil {
		return err
	}
	defer func() { _ = use.Close() }()
	keep, stop := context.WithCancel(ctx)
	var done chan struct{}
	var warnings bytes.Buffer
	activate := func() error {
		if time.Until(s.Expires) <= p.ttl/2 {
			if err := p.renewIfNeeded(ctx, s.ID); err != nil {
				return err
			}
		}
		done = make(chan struct{})
		hb := p
		hb.diag = &warnings
		go hb.heartbeat(keep, s.ID, done)
		return nil
	}
	defer func() {
		stop()
		if done == nil {
			return
		}
		<-done
		_, _ = io.Copy(p.diag, &warnings)
		if p.beforeCreate != nil && (ctx.Err() != nil || result != nil) {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		err := p.locked(cleanup, func(current sessionState) error {
			if err := syscall.Flock(int(use.Fd()), syscall.LOCK_UN); err != nil {
				return err
			}
			busy, err := p.busy()
			if err != nil || busy || current.ID != s.ID {
				return err
			}
			return p.renew(cleanup, current)
		})
		if err != nil {
			if result == nil {
				result = err
			} else {
				_, _ = fmt.Fprintf(p.diag, "nova: %v\n", err)
			}
		}
	}()
	builder := config.Builder{Host: s.Host, Routes: p.policy.Routes[s.Host]}
	if p.BoatClientID != "" {
		builder.NativeBoat = true
		builder.SSHConfig = p.boat().SSHConfig(s.ID)
	}
	return execute(builder, activate)
}

func (p pool) manage(ctx context.Context, action string, out io.Writer) error {
	return p.locked(ctx, func(s sessionState) error {
		if s.ID == "" {
			_, err := fmt.Fprintf(out, "%s: no active lease\n", p.provider)
			return err
		}
		busy, err := p.busy()
		if err != nil {
			return err
		}
		if action == "stop" {
			if busy {
				return fmt.Errorf("%s lease %s is in use", p.provider, s.ID)
			}
			if err := p.remove(ctx, s); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "%s: stopped %s\n", p.provider, s.ID)
			return err
		}
		status := "busy"
		if !busy {
			ok, err := p.alive(ctx, s)
			if err != nil {
				return err
			}
			status = "expired or incomplete"
			if ok {
				status = "warm"
			}
		}
		d := displayFor(out)
		d.field("Provider", p.provider)
		d.field("Status", d.status(status))
		d.field("Lease", s.ID)
		if s.Host != "" {
			d.field("Host", s.Host)
		}
		return d.writeField("Expires", s.Expires.Format(time.RFC3339))
	})
}
