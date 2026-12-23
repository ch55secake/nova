package boatprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
)

var ErrGone = errors.New("expired Boat lease")
var validLease = regexp.MustCompile(`^nova-[a-z2-7]{26}$`)

type lease struct {
	client    boat.Client
	name, dir string
	seconds   int
	connect   func(context.Context, string) error
}

func (p Provider) Run(ctx context.Context, action, name string) (string, error) {
	if !validLease.MatchString(name) {
		return "", errors.New("invalid Nova lease ID")
	}
	l := lease{
		client: boat.Client{Tokens: p, Transport: p.transport},
		name:   name, dir: filepath.Join(p.Home, ".ssh", "nova-boat", name),
		seconds: int(p.TTL / time.Second), connect: connect,
	}
	err := l.run(ctx, action)
	if e, ok := errors.AsType[*boat.HTTPError](err); ok && e.Status == http.StatusUnauthorized {
		return "", fmt.Errorf("%w; run nova providers login %s", err, p.Name)
	}
	return name, err
}

func (l lease) run(ctx context.Context, action string) error {
	path := filepath.Join(l.dir, "id")
	if action == "create" {
		return l.create(ctx, path)
	}
	data, err := os.ReadFile(path)
	if action == "destroy" && os.IsNotExist(err) {
		return l.recoverCreate(ctx)
	}
	if err != nil {
		return err
	}
	id := string(data)
	switch action {
	case "renew":
		_, err := l.client.ExtendSandbox(ctx, id, l.seconds)
		return err
	case "check", "destroy":
		vm, err := l.client.GetSandbox(ctx, id)
		if errors.Is(err, boat.ErrSandboxNotFound) {
			if action == "check" {
				return ErrGone
			}
			return os.RemoveAll(l.dir)
		}
		if err != nil {
			return err
		}
		if vm.Labels["nova-lease"] != l.name {
			return errors.New("unexpected Boat sandbox lease label")
		}
		if action == "destroy" {
			if err := l.delete(ctx, id); err != nil {
				return err
			}
			return os.RemoveAll(l.dir)
		}
		switch vm.State {
		case "archived", "deleted":
			return ErrGone
		case "ready", "running", "idle":
			if err := l.connect(ctx, l.name); err == nil {
				return nil
			}
			// A roaming client may have changed addresses.
			policy, err := l.network(ctx)
			if err != nil {
				return err
			}
			if _, err := l.client.SetNetwork(ctx, id, policy); err != nil {
				return err
			}
			if _, err := l.client.WaitNetwork(ctx, id); err != nil {
				return err
			}
			return l.connect(ctx, l.name)
		default:
			return fmt.Errorf("unexpected Boat sandbox state: %s", vm.State)
		}
	default:
		return fmt.Errorf("unknown Boat operation %q", action)
	}
}

func (l lease) create(ctx context.Context, path string) error {
	// Fail before leaving any local lease state if sign-in is required.
	if _, err := l.client.Tokens.AccessToken(ctx); err != nil {
		return err
	}
	policy, err := l.network(ctx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	created, err := l.client.CreateSandbox(ctx, boat.CreateSandboxRequest{
		Name: l.name, Labels: map[string]string{"nova-lease": l.name},
		TTLSeconds: l.seconds, NoEnv: true, Snapshots: new(false), Monitoring: new(false),
		Network: &policy,
	}, l.name)
	if err != nil {
		return err
	}
	id := created.Sandbox.ID
	if err := os.WriteFile(path, []byte(id), 0600); err != nil {
		return err
	}
	vm, err := l.client.WaitReady(ctx, id)
	if err != nil {
		return err
	}
	if err := l.setupSSH(ctx, vm); err != nil {
		return err
	}
	return l.connect(ctx, l.name)
}

// A cancelled create may have reached Boat before its ID was saved. Collect
// the whole result set before deleting so pagination is stable.
func (l lease) recoverCreate(ctx context.Context) error {
	if _, err := os.Stat(l.dir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	options := boat.ListOptions{Labels: []string{"nova-lease=" + l.name}}
	var ids []string
	for {
		page, err := l.client.ListSandboxes(ctx, options)
		if err != nil {
			return err
		}
		for _, vm := range page.Sandboxes {
			if vm.Labels["nova-lease"] == l.name {
				ids = append(ids, vm.ID)
			}
		}
		if !page.PageInfo.HasMore {
			break
		}
		options.Cursor = page.PageInfo.NextCursor
	}
	for _, id := range ids {
		if err := l.delete(ctx, id); err != nil {
			return err
		}
	}
	return os.RemoveAll(l.dir)
}

func (l lease) delete(ctx context.Context, id string) error {
	op, err := l.client.DeleteSandbox(ctx, id)
	for err == nil && op.Status != "completed" {
		if op.Status == "failed" || op.Status == "cancelled" {
			return fmt.Errorf("delete Boat sandbox (operation %s): %s", op.ID, op.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		op, err = l.client.GetDeletion(ctx, op.ID)
	}
	return err
}
