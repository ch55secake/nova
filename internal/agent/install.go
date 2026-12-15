package agent

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed init.zsh
var initZsh string

const hook = `[[ ! -r "$HOME/.nova/agents/init.zsh" ]] || source "$HOME/.nova/agents/init.zsh" # nova agents`

// A custom directory is a self-contained output for declarative installs.
// Only the default install edits the user's startup file.
func Integrate(action, dir string) (string, error) {
	var startup string
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".nova", "agents")
		base := os.Getenv("ZDOTDIR")
		if base == "" {
			base = home
		}
		startup = filepath.Join(base, ".zshenv")
	}
	init := filepath.Join(dir, "init.zsh")
	bin := filepath.Join(dir, "bin")
	link := filepath.Join(dir, "nova")
	if action != "status" {
		if err := checkDirectory(dir); err != nil {
			return "", err
		}
	}
	if action == "status" {
		if _, err := os.Stat(init); os.IsNotExist(err) {
			return "Agent integration not installed", nil
		} else if err != nil {
			return "", err
		}
		if !sameExecutable(link) || slices.ContainsFunc(tools, func(tool string) bool {
			dest, err := os.Readlink(filepath.Join(bin, tool))
			return err != nil || dest != "../nova"
		}) {
			return "Agent integration needs refresh: rerun nova integrate agents", nil
		}
		if startup != "" {
			data, err := os.ReadFile(startup)
			if err != nil && !os.IsNotExist(err) {
				return "", err
			}
			if !strings.Contains("\n"+string(data)+"\n", "\n"+hook+"\n") {
				return "Agent startup hook missing: rerun nova integrate agents", nil
			}
		}
		return "Agent integration installed: " + init, nil
	}
	if action == "remove" {
		if startup != "" {
			if err := editStartup(startup, false); err != nil {
				return "", err
			}
		}
		for _, name := range tools {
			path := filepath.Join(bin, name)
			if dest, _ := os.Readlink(path); dest == "../nova" {
				if err := os.Remove(path); err != nil {
					return "", err
				}
			}
		}
		for _, path := range []string{link, bin, init} {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
		return "Agent integration removed", nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return "", err
	}
	if err := replace(init, initZsh, 0o600); err != nil {
		return "", err
	}
	if err := symlink(exe, link); err != nil {
		return "", err
	}
	for _, name := range tools {
		if err := symlink("../nova", filepath.Join(bin, name)); err != nil {
			return "", err
		}
	}
	if startup != "" {
		if err := editStartup(startup, true); err != nil {
			return "", err
		}
	}
	return "Agent integration installed: " + init, nil
}

// Never treat an arbitrary --dir or a symlinked bin directory as our own.
func checkDirectory(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	owned := len(entries) == 0
	for _, entry := range entries {
		switch entry.Name() {
		case "nova":
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
		case "bin":
			if entry.IsDir() {
				continue
			}
		case "init.zsh":
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
				if err == nil && strings.HasPrefix(string(data), "# Nova agent integration\n") {
					owned = true
					continue
				}
			}
		}
		return fmt.Errorf("not a dedicated Nova integration directory: %s", dir)
	}
	if !owned {
		return fmt.Errorf("missing Nova integration marker in %s", dir)
	}
	return nil
}

func symlink(target, name string) error {
	old, err := os.Readlink(name)
	if err == nil {
		if old == target {
			return nil
		}
		if target == "../nova" {
			return fmt.Errorf("refusing to replace unrelated shim %s", name)
		}
		if err := os.Remove(name); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, name)
}

func editStartup(path string, install bool) error {
	mode := os.FileMode(0o600)
	var text string
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is managed or not a regular file; use nova integrate agents --dir DIR and source DIR/init.zsh", path)
		}
		mode = info.Mode().Perm()
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text = string(data)
	} else if !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(text, "\n")
	if slices.Contains(lines, hook) == install {
		return nil
	}
	if install {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += hook + "\n"
	} else {
		text = strings.Join(slices.DeleteFunc(lines, func(line string) bool { return line == hook }), "\n")
	}
	return replace(path, text, mode)
}

func replace(path, text string, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".nova-init-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.WriteString(text)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
