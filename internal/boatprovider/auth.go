// Package boatprovider implements Nova's warm lease operations using the Boat API.
package boatprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
	"github.com/zalando/go-keyring"
)

type Provider struct {
	Name, ClientID, Home string
	TTL                  time.Duration
	transport            boat.Transport
}

const service = "nova.boat.dev"

var scopes = []string{"sandbox.read", "sandbox.create", "sandbox.update", "sandbox.delete-own", "exec", "network.write"}

func (p Provider) account() string { return p.Name + ":" + p.ClientID }

func checkScopes(t boat.Tokens) error {
	for _, scope := range scopes {
		if !t.HasScope(scope) {
			return fmt.Errorf("missing Boat permission: %s", scope)
		}
	}
	return nil
}

func (p Provider) Login(ctx context.Context, diag io.Writer) (boat.Tokens, error) {
	oauth, err := boat.Discover(ctx, p.ClientID, p.transport)
	if err != nil {
		return boat.Tokens{}, err
	}
	return authorize(ctx, oauth, func(link string) {
		launcher := "xdg-open"
		if runtime.GOOS == "darwin" {
			launcher = "/usr/bin/open"
		}
		_, _ = fmt.Fprintln(diag, "Finish Boat sign-in in your browser:", link)
		go func() { _ = exec.CommandContext(ctx, launcher, link).Run() }()
	})
}

func authorize(ctx context.Context, oauth *boat.OAuth, open func(string)) (boat.Tokens, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return boat.Tokens{}, err
	}
	host := fmt.Sprintf("localhost:%d", listener.Addr().(*net.TCPAddr).Port)
	attempt, err := oauth.Begin("http://"+host+"/callback", scopes...)
	if err != nil {
		_ = listener.Close()
		return boat.Tokens{}, err
	}
	type result struct {
		tokens boat.Tokens
		err    error
	}
	done := make(chan result, 2)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Host != host || r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		tokens, err := attempt.Exchange(ctx, "http://"+host+r.URL.RequestURI())
		if errors.Is(err, boat.ErrCallback) {
			http.Error(w, "Invalid callback", http.StatusBadRequest)
			return
		}
		if err == nil {
			err = checkScopes(tokens)
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = fmt.Fprintln(w, "Return to Nova to check the sign-in result.")
		done <- result{tokens, err}
	})
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			done <- result{err: err}
		}
	}()
	defer func() { _ = server.Close() }()
	open(attempt.URL())
	select {
	case <-ctx.Done():
		return boat.Tokens{}, ctx.Err()
	case res := <-done:
		_ = server.Shutdown(ctx)
		return res.tokens, res.err
	}
}

// SaveLogin runs under the provider gate. Check the proposed grant before
// changing the keyring, even when the old grant can no longer be refreshed.
func (p Provider) SaveLogin(ctx context.Context, name string, tokens boat.Tokens) error {
	if name != "" {
		l, err := p.lease(name, boat.StaticToken(tokens.AccessToken))
		if err != nil {
			return err
		}
		ids, err := l.sandboxIDs(ctx)
		if err == nil && len(ids) == 0 {
			err = errors.New("no matching Boat sandbox visible")
		}
		if err != nil {
			return fmt.Errorf("verify access to %s: %w; sign in with the original account or run nova providers stop %s first", name, err, p.Name)
		}
	}
	return p.save(tokens)
}

func (p Provider) save(tokens boat.Tokens) error {
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return keyring.Set(service, p.account(), string(data))
}

func (p Provider) load() (boat.Tokens, error) {
	var tokens boat.Tokens
	data, err := keyring.Get(service, p.account())
	if err != nil {
		return tokens, fmt.Errorf("read Boat credentials: %w", err)
	}
	if json.Unmarshal([]byte(data), &tokens) != nil || tokens.RefreshToken == "" {
		return tokens, errors.New("no usable Boat session")
	}
	return tokens, nil
}

// The caller holds the provider gate from load through save. Invalidate the
// old pair before rotation: a crash or lost response must not cause a later
// process to replay a refresh token that may have already been consumed.
func (p Provider) AccessToken(ctx context.Context) (string, error) {
	tokens, err := p.load()
	if err == nil && time.Until(tokens.Expiry) < time.Minute {
		oauth, discoveryErr := boat.Discover(ctx, p.ClientID, p.transport)
		if discoveryErr != nil {
			return "", discoveryErr
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// A permanent builder can win the race at any instant. Once rotation
		// starts, finish saving the grant even if overflow is withdrawn.
		rotation, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := p.save(boat.Tokens{}); err != nil {
			return "", err
		}
		tokens, err = oauth.Refresh(rotation, tokens.RefreshToken)
		if err == nil {
			err = p.save(tokens)
		}
	}
	if err == nil {
		err = checkScopes(tokens)
	}
	if err != nil {
		return "", fmt.Errorf("%w; run nova provider login %s", err, p.Name)
	}
	return tokens.AccessToken, nil
}

func (p Provider) Logout(ctx context.Context) error {
	tokens, err := p.load()
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	oauth, err := boat.Discover(ctx, p.ClientID, p.transport)
	if err != nil {
		return err
	}
	if err := oauth.Revoke(ctx, tokens.RefreshToken); err != nil {
		return err
	}
	return keyring.Delete(service, p.account())
}
