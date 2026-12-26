package remote

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/worker"
)

// Exercise the real installation scripts with a local shell and isolated HOME.
func localSSH(t testing.TB) SSH {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "builder home"))
	if err := os.MkdirAll(os.Getenv("HOME"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	script := `#!/bin/sh
if [ -n "$NOVA_SSH_CALLS" ]; then echo ssh >> "$NOVA_SSH_CALLS"; fi
if [ -n "$NOVA_TEST_SSH_CONFIG" ]; then
  while [ "$#" -gt 0 ] && [ "$1" != -F ]; do shift; done
  [ "$2" = "$NOVA_TEST_SSH_CONFIG" ] || exit 17
  shift 2
fi
while [ "$#" -gt 0 ] && [ "$1" != test ] && [ "$1" != other ] && [ "$1" != vm ]; do shift; done
if [ "$1" = other ] || [ "$1" = vm ]; then export HOME="$HOME-$1"; fi
shift
cd "$HOME" || exit 1
if [ "$1" = rsync ]; then exec "$@"; fi
if [ -n "$TRUNCATE_UPLOAD" ]; then
  exec /bin/sh -c "$*" </dev/null
fi
exec /bin/sh -c "$*"
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return SSH{Host: "test", Stderr: &bytes.Buffer{}}
}

var greeting = fmt.Sprintf(`#!/bin/sh
echo '{"protocol":%d,"platform":"linux/amd64"}'
`, worker.Protocol)

func TestWorkerLifecycle(t *testing.T) {
	client := localSSH(t)
	deploy := func(binary string, reused bool) string {
		t.Helper()
		d, err := client.deploy(t.Context(), "linux/amd64", []byte(binary))
		if err != nil || d.Reused != reused {
			t.Fatalf("deploy: %+v, %v, stderr: %v", d, err, client.Stderr)
		}
		return filepath.Join(os.Getenv("HOME"), ".nova", "workers", d.Digest, "nova-worker")
	}
	old := deploy(greeting, false)
	deploy(greeting, true)
	if err := os.WriteFile(old, []byte("corrupt"), 0o700); err != nil {
		t.Fatal(err)
	}
	deploy(greeting, false)
	next := deploy(greeting+"# upgrade\n", false)
	if next == old {
		t.Fatal("upgrade reused the old worker path")
	}
	deploy(greeting, true)
}

func TestTruncatedUpload(t *testing.T) {
	client := localSSH(t)
	t.Setenv("TRUNCATE_UPLOAD", "1")
	_, err := client.deploy(t.Context(), "linux/amd64", []byte(greeting))
	if err == nil || !strings.Contains(client.Stderr.(*bytes.Buffer).String(), "checksum mismatch") {
		t.Fatalf("expected checksum failure, got %v, %v", err, client.Stderr)
	}
	files, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".nova", "workers", "*", "*"))
	if err != nil || len(files) != 0 {
		t.Fatalf("incomplete upload left files: %v, %v", files, err)
	}
}

func TestRejectIncompatibleWorker(t *testing.T) {
	client := localSSH(t)
	for _, script := range []string{greeting, strings.Replace(greeting, `"protocol":`, `"protocol":-`, 1)} {
		platform := "linux/amd64"
		if script == greeting {
			platform = "darwin/arm64"
		}
		_, err := client.deploy(t.Context(), platform, []byte(script))
		if err == nil || !strings.Contains(err.Error(), "unexpected worker") {
			t.Fatalf("accepted incompatible greeting: %v", err)
		}
	}
}
