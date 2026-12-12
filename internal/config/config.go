package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Default  string             `toml:"default_builder"`
	Builders map[string]Builder `toml:"builders"`
}

type Builder struct {
	Host     string `toml:"host"`
	MaxJobs  *int   `toml:"max_jobs,omitempty"`
	Fallback string `toml:"fallback,omitempty"`
}

// An omitted limit asks the builder to size itself at admission time.
func (b Builder) JobLimit() int {
	if b.MaxJobs == nil {
		return 0
	}
	return *b.MaxJobs
}

var alias = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func (c Config) validate() error {
	if _, ok := c.Builders[c.Default]; !ok && c.Default != "" {
		return fmt.Errorf("unknown default builder %q", c.Default)
	}
	for name, b := range c.Builders {
		for _, value := range []string{name, b.Host} {
			if !alias.MatchString(value) {
				return fmt.Errorf("invalid builder name or SSH alias %q", value)
			}
			label, _, _ := strings.Cut(value, ".")
			if strings.EqualFold(label, "gt3rs") {
				return fmt.Errorf("%q is excluded from the builder fleet", value)
			}
		}
		if b.MaxJobs != nil && *b.MaxJobs < 1 {
			return fmt.Errorf("builder %q: max_jobs must be positive", name)
		}
		if b.Fallback != "" {
			other, ok := c.Builders[b.Fallback]
			if !ok {
				return fmt.Errorf("builder %q: unknown fallback %q; register it first or clear it with --fallback=''", name, b.Fallback)
			}
			if b.Host == other.Host {
				return fmt.Errorf("builder %q: fallback must use a different SSH host", name)
			}
		}
	}
	return nil
}

func Load(path string) (Config, error) {
	c := Config{Builders: make(map[string]Builder)}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&c); err != nil {
		return c, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, c.validate()
}

func (c Config) Save(path string) error {
	if err := c.validate(); err != nil {
		return err
	}
	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
