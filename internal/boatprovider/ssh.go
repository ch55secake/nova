package boatprovider

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	boat "github.com/caelurium/boat-sdk-go"
	"golang.org/x/crypto/ssh"
)

func (l lease) network(ctx context.Context) (boat.NetworkPolicy, error) {
	client := http.Client{Timeout: 10 * time.Second, Transport: l.client.Transport.RoundTripper,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.ipify.org", nil)
	if err != nil {
		return boat.NetworkPolicy{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return boat.NetworkPolicy{}, fmt.Errorf("look up SSH client IPv4: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	ip, parseErr := netip.ParseAddr(strings.TrimSpace(string(data)))
	if resp.StatusCode != http.StatusOK || err != nil || parseErr != nil || !ip.Is4() {
		return boat.NetworkPolicy{}, errors.New("could not determine SSH client IPv4 from api.ipify.org")
	}
	return boat.NetworkPolicy{Inbound: "boat-only", InboundAllow: []string{ip.String()}}, nil
}

func (p Provider) SSHConfig(name string) string {
	return filepath.Join(p.Home, ".ssh", "nova-boat", name, "config")
}

func (p Provider) connect(ctx context.Context, name string) error {
	cmd := exec.CommandContext(ctx, "ssh", "-F", p.SSHConfig(name), "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "--", name, "command -v git && command -v rsync")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("check Boat SSH, git and rsync: %w", err)
	}
	return nil
}

func (l lease) setupSSH(ctx context.Context, vm boat.Sandbox) error {
	endpoint := vm.SSHEndpoint
	if endpoint == "" {
		endpoint = net.JoinHostPort(vm.IP, "22")
	}
	addr, err := netip.ParseAddrPort(endpoint)
	if err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" {
		return errors.New("invalid Boat SSH endpoint")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	key, err := ssh.MarshalPrivateKey(priv, l.name)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(l.dir, "key"), pem.EncodeToMemory(key), 0600); err != nil {
		return err
	}
	public, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	// Exchange only public keys via the authenticated API. No trust-on-first-use.
	result, err := l.client.Exec(ctx, vm.ID, boat.Command{
		Command: `umask 077; mkdir -p "$HOME/.ssh" && cat >> "$HOME/.ssh/authorized_keys" && cat /etc/ssh/ssh_host_ed25519_key.pub`,
		Stdin:   string(ssh.MarshalAuthorizedKey(public)), TimeoutSeconds: 15,
	})
	if err != nil {
		return err
	}
	host, _, _, _, err := ssh.ParseAuthorizedKey([]byte(result.Stdout))
	if !result.Success || result.StdoutTruncated || err != nil || host.Type() != ssh.KeyAlgoED25519 {
		return errors.New("could not exchange Boat SSH public keys")
	}
	known := append([]byte(l.name+" "), ssh.MarshalAuthorizedKey(host)...)
	if err := os.WriteFile(filepath.Join(l.dir, "known_hosts"), known, 0600); err != nil {
		return err
	}
	config := fmt.Sprintf(`Host %[1]s
  HostName %[2]s
  Port %[3]d
  User user
  IdentityFile ~/.ssh/nova-boat/%[1]s/key
  IdentitiesOnly yes
  AddKeysToAgent no
  HostKeyAlias %[1]s
  UserKnownHostsFile ~/.ssh/nova-boat/%[1]s/known_hosts
  StrictHostKeyChecking yes
  ControlMaster auto
  ControlPath ~/.ssh/boat-%[1]s
  ControlPersist 60s
`, l.name, addr.Addr(), addr.Port())
	path := filepath.Join(l.dir, "config")
	if err := os.WriteFile(path+".tmp", []byte(config), 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
