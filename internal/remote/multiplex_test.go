package remote

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestControlPath(t *testing.T) {
	// macOS's default TempDir is already longer than the socket budget.
	home, err := os.MkdirTemp("/tmp", "n")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	t.Setenv("HOME", home)
	t.Setenv("NOVA_SSH_MULTIPLEX", "1")
	s := SSH{Host: "builder", Multiplex: true}
	path := s.controlPath()
	if path == "" || !strings.Contains(s.rsyncSSH(), path) || !strings.Contains(s.transferCommand(`'\''`), path) {
		t.Fatalf("transfers lost control socket: %q %q", path, s.rsyncSSH())
	}
	if _, err := exec.LookPath("ssh"); err == nil {
		args := append([]string{"-G", "-F", "/dev/null"}, s.sshArgs()...)
		out, err := exec.CommandContext(t.Context(), "ssh", append(args, s.Host)...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "controlmaster auto") ||
			!strings.Contains(string(out), "controlpersist 30") || !strings.Contains(string(out), strings.TrimSuffix(path, "%C")) {
			t.Fatalf("OpenSSH settings: %s %v", out, err)
		}
	}
	s.Host = "backup"
	if other := s.controlPath(); other == "" || other == path {
		t.Fatalf("alias collision: %q", other)
	}
	s.SSHConfig = "lease's config"
	if s.controlPath() != "" || !strings.HasSuffix(s.rsyncSSH(), `-F 'lease''s config'`) ||
		!strings.HasSuffix(s.transferCommand(`'\''`), `-F 'lease'\''s config'`) {
		t.Fatal("interfered with lease configuration")
	}
	s.SSHConfig = ""
	if err := os.Chmod(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if s.controlPath() != "" {
		t.Fatal("shared control directory")
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_SSH_MULTIPLEX", "0")
	if s.controlPath() != "" {
		t.Fatal("ignored opt-out")
	}
}
