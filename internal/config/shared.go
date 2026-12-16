package config

import (
	"path/filepath"
	"slices"
)

// Only the mount and identity helper are needed by an authorized worker.
type SharedCache struct {
	Path      string   `toml:"path"`
	Namespace string   `toml:"namespace"`
	Identity  string   `toml:"identity"`
	EntryMiB  int64    `toml:"max_entry_mib"`
	MaxMiB    int64    `toml:"max_mib"`
	Hosts     []string `toml:"trusted_hosts" json:"-"`
	Providers []string `toml:"trusted_providers" json:"-"`
	Project   string   `toml:"project" json:"-"`
	Dir       string   `toml:"dir" json:"-"`
	Command   []string `toml:"command" json:"-"`
	Output    string   `toml:"output" json:"-"`
}

func (s SharedCache) valid() bool {
	return filepath.IsAbs(s.Path) && filepath.IsAbs(s.Identity) && alias.MatchString(s.Namespace) &&
		s.EntryMiB > 0 && s.EntryMiB <= s.MaxMiB && s.MaxMiB < 1<<40 && len(s.Hosts)+len(s.Providers) > 0 &&
		filepath.IsAbs(s.Project) && filepath.IsLocal(s.Dir) && len(s.Command) > 0 && filepath.IsLocal(s.Output)
}

// Provider trust applies only to aliases returned by a user-managed lease,
// never to a similarly named builder in a mutable registration file.
func (s *SharedCache) ForLease(provider, host string) *SharedCache {
	if s == nil || !slices.Contains(s.Providers, provider) {
		return nil
	}
	copy := *s
	copy.Hosts = []string{host}
	return &copy
}

func (s *SharedCache) Allows(root, dir string, argv, outputs []string) bool {
	return s != nil && s.Project == root && s.Dir == dir && slices.Equal(s.Command, argv) && len(outputs) == 1 && outputs[0] == s.Output
}
