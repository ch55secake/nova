package boatprovider

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/ssh"
)

type mockAPI http.HandlerFunc

func (m mockAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	m(w, r)
	return w.Result(), nil
}

const metadata = `{"issuer":"https://boat.dev","authorization_endpoint":"https://boat.dev/auth","token_endpoint":"https://boat.dev/token","revocation_endpoint":"https://boat.dev/revoke"}`

func TestLoginRefreshLogout(t *testing.T) {
	keyring.MockInit()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := Provider{Name: "cloud", ClientID: "public"}
	var grants int
	var revoked bool
	p.transport.RoundTripper = mockAPI(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_, _ = io.WriteString(w, metadata)
		case "/token":
			grants++
			if grants == 1 && r.FormValue("code_verifier") == "" || grants == 2 && r.FormValue("refresh_token") != "r1" {
				t.Error("missing verifier or wrong refresh token")
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"a%[1]d","refresh_token":"r%[1]d","expires_in":3600,"token_type":"Bearer","scope":"%[2]s"}`, grants, strings.Join(scopes, " "))
		case "/revoke":
			revoked = r.FormValue("token") == "r2"
		default:
			t.Error(r.URL.Path)
		}
	})
	oauth, err := boat.Discover(ctx, p.ClientID, p.transport)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := authorize(ctx, oauth, func(link string) {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range []string{"wrong", u.Query().Get("state")} {
			q := url.Values{"iss": {"https://boat.dev"}, "code": {"test"}, "state": {state}}
			req, err := http.NewRequestWithContext(ctx, "GET", u.Query().Get("redirect_uri")+"?"+q.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if (resp.StatusCode == 400) != (state == "wrong") {
				t.Fatal(resp.Status)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens.Expiry = time.Now()
	if err := p.SaveLogin(ctx, "", tokens); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if token, err := p.AccessToken(ctx); err != nil || token != "a2" {
			t.Fatal("rotation", err)
		}
	}
	if err := p.Logout(ctx); err != nil || !revoked || grants != 2 {
		t.Fatal("revoke", err)
	}
	if _, err := p.AccessToken(ctx); err == nil || !strings.Contains(err.Error(), "nova provider login cloud") {
		t.Fatal(err)
	}
}

func TestFailedRotation(t *testing.T) {
	keyring.MockInit()
	p := Provider{Name: "test", ClientID: "public"}
	var requests int
	p.transport.RoundTripper = mockAPI(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = io.WriteString(w, metadata)
			return
		}
		requests++
		w.WriteHeader(503)
	})
	if err := p.save(boat.Tokens{RefreshToken: "once"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := p.AccessToken(t.Context()); err == nil {
			t.Fatal("accepted failed rotation")
		}
	}
	if requests != 1 {
		t.Fatal("replayed uncertain grant")
	}
	if checkScopes(boat.Tokens{Scope: "sandbox.read sandbox.create"}) == nil {
		t.Fatal("missing cleanup permission accepted")
	}
}

func TestInterruptedCreateCleanup(t *testing.T) {
	l := lease{dir: filepath.Join(t.TempDir(), "partial"), name: "nova-abcdefghijklmnopqrstuvwxyz"}
	l.client.Tokens = boat.StaticToken("test")
	var calls []string
	l.client.Transport.RoundTripper = mockAPI(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == "DELETE" {
			_, _ = io.WriteString(w, `{"ok":true,"operation":{"id":"op","status":"completed"}}`)
			return
		}
		if r.URL.Path == "/api/v1/sandboxes/own" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"sandbox_not_found"}`)
			return
		}
		if r.URL.Query().Get("label") != "nova-lease="+l.name {
			t.Fatal("missing cleanup filter")
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = fmt.Fprintf(w, `{"ok":true,"sandboxes":[{"id":"owned","labels":{"nova-lease":%q}}],"pageInfo":{"hasMore":true,"nextCursor":"page2"}}`, l.name)
		case "page2":
			_, _ = io.WriteString(w, `{"ok":true,"sandboxes":[{"id":"other","labels":{"nova-lease":"other"}}]}`)
		default:
			t.Fatal("unexpected cursor")
		}
	})
	for _, id := range []string{"", "bad/id", "own"} {
		calls = nil
		if err := os.Mkdir(l.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if id != "" {
			if err := os.WriteFile(filepath.Join(l.dir, "id"), []byte(id), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := l.run(t.Context(), "destroy"); err != nil {
			t.Fatal(err)
		}
		want := "GET /api/v1/sandboxes,GET /api/v1/sandboxes,DELETE /api/v1/sandboxes/owned"
		if id == "own" {
			want = "GET /api/v1/sandboxes/own," + want
		}
		if strings.Join(calls, ",") != want {
			t.Fatal(calls)
		}
		if _, err := os.Stat(l.dir); !os.IsNotExist(err) {
			t.Fatal("partial lease directory retained")
		}
	}
}

func TestVerifyLogin(t *testing.T) {
	keyring.MockInit()
	const name = "nova-abcdefghijklmnopqrstuvwxyz"
	p := Provider{Name: "boat", Home: t.TempDir()}
	dir := filepath.Dir(p.SSHConfig(name))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p.transport.RoundTripper = mockAPI(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/api/v1/sandboxes" {
			label := "unrelated"
			if r.Header.Get("Authorization") == "Bearer owner" {
				label = name
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"sandboxes":[{"id":"bx_test","labels":{"nova-lease":%q}}]}`, label)
			return
		}
		if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/api/v1/sandboxes/bx_") {
			t.Fatal(r.Method, r.URL.Path)
		}
		switch {
		case r.URL.Path != "/api/v1/sandboxes/bx_test" || r.Header.Get("Authorization") == "Bearer other":
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"code":"sandbox_not_found"}`)
		case r.Header.Get("Authorization") == "Bearer owner":
			_, _ = fmt.Fprintf(w, `{"ok":true,"sandbox":{"id":"bx_test","labels":{"nova-lease":%q},"state":"running"}}`, name)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"sandbox":{"id":"bx_test","state":"running"}}`)
		}
	})
	for _, id := range []string{"bx_test\n", "", "bad/id", "bx_t", "bx_other"} {
		if err := os.WriteFile(filepath.Join(dir, "id"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.save(boat.Tokens{RefreshToken: "original"}); err != nil {
			t.Fatal(err)
		}
		for _, token := range []string{"other", "unrelated", "owner"} {
			grant := boat.Tokens{AccessToken: token, RefreshToken: "new"}
			allowed := token == "owner" && id != "bx_other"
			if err := p.SaveLogin(t.Context(), name, grant); (err == nil) != allowed {
				t.Errorf("login as %s (id=%q): %v", token, id, err)
			}
			want := "original"
			if allowed {
				want = "new"
			}
			if saved, err := p.load(); err != nil || saved.RefreshToken != want {
				t.Fatalf("wrong credentials after login as %s (id=%q): %v", token, id, err)
			}
		}
	}
}

func TestLease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const name = "nova-abcdefghijklmnopqrstuvwxyz"
	const path = "/api/v1/sandboxes/bx_test"
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	hostKey := string(ssh.MarshalAuthorizedKey(key))
	dir := filepath.Join(t.TempDir(), "lease")
	connections, status := 0, 200
	var renewed, updated, deleted bool
	l := lease{name: name, dir: dir, seconds: 600, connect: func(context.Context, string) error {
		connections++
		if connections == 2 {
			return errors.New("network changed")
		}
		return nil
	}}
	l.client.Tokens = boat.StaticToken("test")
	l.client.Transport.RoundTripper = mockAPI(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "api.ipify.org" {
			if r.Header.Get("Authorization") != "" {
				t.Error("token sent to IP service")
			}
			_, _ = io.WriteString(w, "192.0.2.1")
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/sandboxes":
			var body boat.CreateSandboxRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil || !body.NoEnv || body.TTLSeconds != 600 || body.Labels["nova-lease"] != name || r.Header.Get("Idempotency-Key") != name || body.Network.InboundAllow[0] != "192.0.2.1" {
				t.Error("unexpected create policy")
			}
			_, _ = io.WriteString(w, `{"ok":true,"sandbox":{"id":"bx_test"}}`)
		case "GET " + path:
			if status != 200 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"code":"sandbox_not_found"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"sandbox":{"id":"bx_test","labels":{"nova-lease":%q},"state":"running","sshEndpoint":"192.0.2.2:2222"}}`, name)
		case "POST " + path + "/commands":
			var cmd boat.Command
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || !strings.HasPrefix(cmd.Stdin, "ssh-ed25519 ") {
				t.Error("expected public key")
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"success":true,"stdout":%q}`, hostKey)
		case "PATCH " + path:
			renewed = true
			_, _ = io.WriteString(w, `{"ok":true,"sandbox":{"id":"bx_test","state":"running"}}`)
		case "PUT " + path + "/network", "GET " + path + "/network":
			updated = updated || r.Method == "PUT"
			_, _ = io.WriteString(w, `{"ok":true,"network":{"status":"enforced"}}`)
		case "DELETE " + path:
			deleted = true
			_, _ = io.WriteString(w, `{"ok":true,"operation":{"id":"op","status":"completed"}}`)
		default:
			t.Fatal(r.Method, r.URL.Path)
		}
	})
	for _, action := range []string{"create", "check", "renew"} {
		if err := l.run(ctx, action); err != nil {
			t.Fatal(action, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "known_hosts"))
	if err != nil || string(data) != name+" "+hostKey || !renewed || !updated || connections != 3 {
		t.Fatal("lease setup", err)
	}
	for _, code := range []int{401, 403, 503, 404} {
		status = code
		if err := l.run(ctx, "check"); err == nil || errors.Is(err, ErrGone) != (code == 404) || deleted {
			t.Fatal(code, err)
		}
	}
	status = 200
	if err := l.run(ctx, "destroy"); err != nil || !deleted {
		t.Fatal("destroy", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("SSH state retained")
	}
}
