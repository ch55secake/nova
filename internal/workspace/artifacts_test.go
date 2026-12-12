package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestArtifactRules(t *testing.T) {
	root := t.TempDir()
	config := `
[[artifacts]]
command = ["make", "build"]
paths = ["./bin/app", "target/App.app/"]

[[artifacts]]
command = ["make", "test"]
paths = ["reports"]
`
	if err := os.WriteFile(filepath.Join(root, "nova.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Scan(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	build := []string{"make", "build"}
	for _, tc := range []struct {
		argv, override []string
		skip           bool
		want           []string
	}{
		{build, nil, false, []string{"bin/app", "target/App.app"}},
		{[]string{"make", "build", "debug"}, nil, false, nil},
		{[]string{"make build"}, nil, false, nil},
		{build, []string{"logs", "./logs", "file,2"}, false, []string{"logs", "file,2"}},
		{build, nil, true, nil},
	} {
		got, err := p.Outputs(tc.argv, tc.override, tc.skip)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("outputs for %+v: got %q, %v", tc, got, err)
		}
	}
}

func TestInvalidArtifactPaths(t *testing.T) {
	project := &Project{}
	for _, paths := range [][]string{
		{""}, {"."}, {"/tmp/app"}, {"../outside"}, {"dir/../file"}, {".git/config"},
		{"nested/.GIT/hooks"}, {"a\x00b"}, {"bin", "bin/nova"},
	} {
		if _, err := project.Outputs(nil, paths, false); err == nil {
			t.Errorf("accepted %q", paths)
		}
	}
}
