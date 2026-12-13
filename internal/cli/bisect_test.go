package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ch55secake/nova/internal/workspace"
)

func TestRegressionSearch(t *testing.T) {
	revs := []string{"a", "b", "c", "d", "e", "f", "g"}
	for _, mode := range []string{"consistent", "flaky", "unavailable", "wrong endpoint", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			calls := map[string]int{}
			got, err := findRegression(revs, 3, 101, func(rev string) (int, error) {
				calls[rev]++
				if rev == "d" {
					switch mode {
					case "flaky":
						if calls[rev] == 2 {
							return 0, nil
						}
					case "unavailable":
						return 127, nil
					case "disconnect":
						return 0, errors.New("connection lost")
					}
				}
				if rev >= "d" || mode == "wrong endpoint" {
					return 101, nil
				}
				return 0, nil
			})
			if mode == "consistent" {
				if err != nil || got != "d" || calls["a"] != 3 || calls["g"] != 3 || calls["d"] != 3 || len(calls) >= len(revs) {
					t.Fatalf("%s %v %v", got, err, calls)
				}
			} else if got != "" || err == nil || !strings.Contains(err.Error(), "inconclusive") {
				t.Fatalf("false attribution %s: %v", got, err)
			}
		})
	}
}

func TestBisectCheckoutIsolation(t *testing.T) {
	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		t.Helper()
		out, err := bisectGit(t.Context(), args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	git("init", "-q")
	git("config", "user.name", "Nova")
	git("config", "user.email", "nova@example.org")
	if err := os.Mkdir("sub", 0700); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"one", "two", "dirty"} {
		if err := os.WriteFile("sub/input", []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if value != "dirty" {
			git("add", "sub/input")
			git("commit", "-qm", value)
		}
	}
	if _, err := firstParentRange(t.Context(), "HEAD", "HEAD~"); err == nil {
		t.Fatal("reversed history accepted")
	}
	revs, err := firstParentRange(t.Context(), "HEAD~", "HEAD")
	if err != nil || len(revs) != 2 {
		t.Fatalf("%v: %v", revs, err)
	}
	before := git("worktree", "list", "--porcelain")
	stop := errors.New("stop")
	err = withRevision(t.Context(), revs[0], "sub", func(p *workspace.Project) error {
		data, err := os.ReadFile(filepath.Join(p.Root, p.Source.Dir, "input"))
		if err != nil || string(data) != "one" || !p.Source.Disposable {
			t.Fatalf("checkout %q: %v", data, err)
		}
		return stop
	})
	if !errors.Is(err, stop) || before != git("worktree", "list", "--porcelain") {
		t.Fatalf("cleanup: %v", err)
	}
	if data, err := os.ReadFile("sub/input"); err != nil || string(data) != "dirty" {
		t.Fatalf("caller changed %q %v", data, err)
	}
}
