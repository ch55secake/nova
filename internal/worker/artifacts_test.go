package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactCache(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("source", "one")
	write("out", "binary")
	req := Request{Argv: []string{"build"}, Artifacts: []string{"out"}}
	req.Source.Files = []string{"source"}
	open := func(platform, version string) *artifactCache {
		t.Helper()
		c, err := openCache(root, req, platform, version)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.tree.Close() })
		return c
	}
	check := func(c *artifactCache, want bool) {
		t.Helper()
		if hit, err := c.restore(); err != nil || hit != want {
			t.Fatalf("hit %v, want %v: %v", hit, want, err)
		}
	}
	c := open("mac", "v1")
	check(c, false)
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	write("out", "modified")
	check(open("linux", "v1"), false)
	check(open("mac", "v2"), false)
	write("source", "two")
	check(open("mac", "v1"), false)
	write("source", "one")
	t.Setenv("HOME", t.TempDir())
	check(open("mac", "v1"), false)
	t.Setenv("HOME", home)
	check(open("mac", "v1"), true)
	if data, err := c.tree.ReadFile("out"); err != nil || string(data) != "binary" {
		t.Fatalf("%q: %v", data, err)
	}
	digest, err := os.ReadFile(c.action)
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(c.dir, string(digest))
	if err := os.WriteFile(blob, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	check(c, false)
	if err := os.Remove(blob); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blob, 0700); err != nil {
		t.Fatal(err)
	}
	check(c, false)
	if data, err := c.tree.ReadFile("out"); err != nil || string(data) != "binary" {
		t.Fatalf("installed corrupt data %q: %v", data, err)
	}
}
