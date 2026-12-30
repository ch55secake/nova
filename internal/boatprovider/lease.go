package boatprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
	"github.com/ch55secake/nova/internal/atomicfile"
)

var ErrGone = errors.New("expired Boat lease")
var validLease = regexp.MustCompile(`^nova-[a-z2-7]{26}$`)

type lease struct {
	client    boat.Client
	name, dir string
	seconds   int
	connect   func(context.Context, string) error
}

func (p Provider) lease(name string, tokens boat.TokenSource) (lease, error) {
	if !validLease.MatchString(name) {
		return lease{}, errors.New("invalid Nova lease ID")
	}
	return lease{
		client: boat.Client{Tokens: tokens, Transport: p.transport},
		name:   name, dir: filepath.Dir(p.SSHConfig(name)),
		seconds: int(p.TTL / time.Second), connect: p.connect,
	}, nil
}

func (p Provider) Run(ctx context.Context, action, name string) (string, error) {
	l, err := p.lease(name, p)
	if err != nil {
		return "", err
	}
	err = l.run(ctx, action)
	if e, ok := errors.AsType[*boat.HTTPError](err); ok && e.Status == http.StatusUnauthorized {
		return "", fmt.Errorf("%w; run nova provider login %s", err, p.Name)
	}
	return name, err
}

func (l lease) sandboxID() (string, error) {
	data, err := os.ReadFile(filepath.Join(l.dir, "id"))
	return strings.TrimSpace(string(data)), err
}

func (l lease) sandbox(ctx context.Context, id string) (boat.Sandbox, error) {
	vm, err := l.client.GetSandbox(ctx, id)
	if err == nil && vm.Labels["nova-lease"] != l.name {
		return boat.Sandbox{}, errors.New("unexpected Boat sandbox lease label")
	}
	return vm, err
}

func (l lease) run(ctx context.Context, action string) error {
	switch action {
	case "create":
		return l.create(ctx)
	case "destroy":
		ids, err := l.sandboxIDs(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := l.delete(ctx, id); err != nil {
				return err
			}
		}
		return os.RemoveAll(l.dir)
	}
	id, err := l.sandboxID()
	if err != nil {
		return err
	}
	switch action {
	case "renew":
		_, err := l.client.ExtendSandbox(ctx, id, l.seconds)
		return err
	case "check":
		vm, err := l.sandbox(ctx, id)
		if errors.Is(err, boat.ErrSandboxNotFound) {
			return ErrGone
		}
		if err != nil {
			return err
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

func (l lease) create(ctx context.Context) error {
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
	if err := atomicfile.Write(filepath.Join(l.dir, "id"), ".id-*", []byte(id), nil); err != nil {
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

// Login and destruction must identify the same sandbox. Older interrupted
// creates could leave a missing or truncated ID. Recover by lease label and
// any usable ID prefix, collecting every page before deleting anything.
func (l lease) sandboxIDs(ctx context.Context) ([]string, error) {
	id, err := l.sandboxID()
	if err == nil {
		if _, err = l.sandbox(ctx, id); err == nil {
			return []string{id}, nil
		}
	}
	if os.IsNotExist(err) {
		if _, err := os.Stat(l.dir); os.IsNotExist(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	} else if errors.Is(err, boat.ErrInvalidID) {
		id = ""
	} else if !errors.Is(err, boat.ErrSandboxNotFound) {
		return nil, err
	}
	options := boat.ListOptions{Labels: []string{"nova-lease=" + l.name}}
	var ids []string
	for {
		page, err := l.client.ListSandboxes(ctx, options)
		if err != nil {
			return nil, err
		}
		for _, vm := range page.Sandboxes {
			if vm.Labels["nova-lease"] == l.name {
				if vm.ID == "" || !strings.HasPrefix(vm.ID, id) {
					return nil, boat.ErrInvalidResponse
				}
				ids = append(ids, vm.ID)
			}
		}
		if !page.PageInfo.HasMore {
			break
		}
		options.Cursor = page.PageInfo.NextCursor
	}
	return ids, nil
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
