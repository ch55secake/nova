package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentLifecycle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	path := filepath.Join(home, ".zshenv")
	const original = "export EDITOR=vi\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"agents", "agents", "status", "remove", "remove"} {
		message, err := Integrate(action, "")
		if err != nil {
			t.Fatal(err)
		}
		if action == "status" && !strings.Contains(message, "installed:") {
			t.Fatal(message)
		}
		want := original
		if action != "remove" {
			want += hook + "\n"
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("after %s: %q %v", action, data, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("startup permissions after %s: %v %v", action, info, err)
		}
	}
	if err := os.Rename(path, path+".managed"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".managed", path); err != nil {
		t.Fatal(err)
	}
	if _, err := Integrate("agents", ""); err == nil {
		t.Fatal("expected refusal to edit symlink")
	}
	if _, err := Integrate("remove", home); err == nil {
		t.Fatal("accepted unrelated install directory")
	}
}
