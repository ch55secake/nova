package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Policy   Policy             `toml:"-"`
	Default  string             `toml:"default_builder"`
	Builders map[string]Builder `toml:"builders"`
}

// Policy is managed separately from mutable registrations. Never load it
// from the project or a directory selected by --config.
type Policy struct {
	Shared      *SharedCache        `toml:"shared_cache"`
	Autoscaling Autoscaling         `toml:"autoscaling"`
	Storage     map[string]Storage  `toml:"storage"`
	Providers   map[string]Provider `toml:"providers"`
	Excluded    []string            `toml:"excluded_hosts"`
	Routes      map[string][]string `toml:"routes"`
}

type Autoscaling struct {
	Enabled      bool   `toml:"enabled"`
	Observe      bool   `toml:"observe_only"`
	Predictive   bool   `toml:"predictive"`
	Provider     string `toml:"provider"`
	Platform     string `toml:"platform"`
	MinQueued    int    `toml:"min_queued"`
	Pressure     string `toml:"pressure_duration"`
	MaxWait      string `toml:"max_wait"`
	MaxInstances int    `toml:"max_instances"`
	Daily        int    `toml:"max_starts_per_day"`
}

func (a Autoscaling) Durations() (time.Duration, time.Duration, error) {
	pressure, err := time.ParseDuration(a.Pressure)
	if err != nil || pressure <= 0 {
		return 0, 0, fmt.Errorf("autoscaling.pressure_duration must be a positive duration")
	}
	wait, err := time.ParseDuration(a.MaxWait)
	if err != nil || wait <= 0 {
		return 0, 0, fmt.Errorf("autoscaling.max_wait must be a positive duration")
	}
	return pressure, wait, nil
}

type Storage struct {
	MaxGiB  int64 `toml:"max_workspace_gib"`
	FreeGiB int64 `toml:"min_free_gib"`
}

func (s Storage) Validate() error {
	if s.MaxGiB < 0 || s.FreeGiB < 0 || s.MaxGiB >= 1<<33 || s.FreeGiB >= 1<<33 {
		return fmt.Errorf("invalid workspace budget or free space limit in GiB")
	}
	return nil
}

type Provider struct {
	BoatClientID string   `toml:"boat_client_id,omitempty"`
	Create       []string `toml:"create"`
	Destroy      []string `toml:"destroy"`
	Check        []string `toml:"check,omitempty"`
	Renew        []string `toml:"renew,omitempty"`
	IdleTimeout  string   `toml:"idle_timeout,omitempty"`
}

// Nova's public PKCE client, registered with http://localhost/callback.
const BoatClientID = "boatapp_xcwPL8xJWmMAhycNNNRoAKHB"

func NativeBoat(idle string) Provider {
	if idle == "" {
		idle = "2h"
	}
	return Provider{BoatClientID: BoatClientID, IdleTimeout: idle}
}

func (p Provider) Lifetime() (time.Duration, error) {
	if p.BoatClientID == "" && p.IdleTimeout == "" && len(p.Check) == 0 && len(p.Renew) == 0 {
		return 0, nil
	}
	ttl, err := time.ParseDuration(p.IdleTimeout)
	if err != nil || ttl < time.Minute || ttl%time.Second != 0 {
		return 0, fmt.Errorf("idle_timeout must be a whole number of seconds, at least 1m")
	}
	if p.BoatClientID != "" {
		if !alias.MatchString(p.BoatClientID) || ttl > 30*24*time.Hour || len(p.Create)+len(p.Destroy)+len(p.Check)+len(p.Renew) != 0 {
			return 0, fmt.Errorf("native Boat providers require a valid public client ID, idle_timeout at most 30 days and no command hooks")
		}
		return ttl, nil
	}
	if len(p.Check) == 0 || !filepath.IsAbs(p.Check[0]) || len(p.Renew) == 0 || !filepath.IsAbs(p.Renew[0]) {
		return 0, fmt.Errorf("idle_timeout requires absolute check and renew commands")
	}
	return ttl, nil
}

type Builder struct {
	NativeBoat bool     `toml:"-"`
	SSHConfig  string   `toml:"-"`
	Storage    Storage  `toml:"-"`
	Routes     []string `toml:"-"`
	Host       string   `toml:"host"`
	MaxJobs    *int     `toml:"max_jobs,omitempty"`
	Fallback   string   `toml:"fallback,omitempty"`
}

// An omitted limit asks the builder to size itself at admission time.
func (b Builder) JobLimit() int {
	if b.MaxJobs == nil {
		return 0
	}
	return *b.MaxJobs
}

var alias = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func (p Policy) CheckHost(value string) error {
	if !alias.MatchString(value) {
		return fmt.Errorf("invalid builder name or SSH alias %q", value)
	}
	label, _, _ := strings.Cut(value, ".")
	for _, blocked := range p.Excluded {
		if strings.EqualFold(blocked, value) || strings.EqualFold(blocked, label) {
			return fmt.Errorf("%q is excluded by user policy", value)
		}
	}
	return nil
}

func (p Policy) validate() error {
	if s := p.Shared; s != nil && !s.valid() {
		return fmt.Errorf("shared_cache requires absolute storage, identity and project paths, a namespace, trusted hosts, exact command, directory, output and positive entry and storage limits")
	}
	if a := p.Autoscaling; a.Enabled {
		if p.Providers[a.Provider].IdleTimeout == "" {
			return fmt.Errorf("autoscaling requires a configured warm provider")
		}
		if a.Platform == "" || a.MinQueued < 1 || a.Daily < 1 || a.MaxInstances != 1 {
			return fmt.Errorf("autoscaling requires platform, positive min_queued and max_starts_per_day, and max_instances = 1")
		}
		if _, _, err := a.Durations(); err != nil {
			return err
		}
	}
	for name, limits := range p.Storage {
		if err := limits.Validate(); err != nil {
			return fmt.Errorf("storage.%s: %w", name, err)
		}
	}
	for name, provider := range p.Providers {
		if !alias.MatchString(name) {
			return fmt.Errorf("invalid provider name %q", name)
		}
		if provider.BoatClientID == "" && (len(provider.Create) == 0 || len(provider.Destroy) == 0 || !filepath.IsAbs(provider.Create[0]) || !filepath.IsAbs(provider.Destroy[0])) {
			return fmt.Errorf("provider %q requires a valid name and absolute create and destroy commands", name)
		}
		if _, err := provider.Lifetime(); err != nil {
			return fmt.Errorf("provider %q: %w", name, err)
		}
	}
	return p.validateRoutes()
}

func (p Policy) validateRoutes() error {
	for host, routes := range p.Routes {
		seen := map[string]bool{}
		for _, endpoint := range append([]string{host}, routes...) {
			if err := p.CheckHost(endpoint); err != nil {
				return err
			}
			if seen[endpoint] {
				return fmt.Errorf("duplicate SSH route %q for %s", endpoint, host)
			}
			seen[endpoint] = true
		}
	}
	return nil
}

func (c Config) validate() error {
	if err := c.Policy.validate(); err != nil {
		return err
	}
	if _, ok := c.Builders[c.Default]; !ok && c.Default != "" {
		return fmt.Errorf("unknown default builder %q", c.Default)
	}
	for name, b := range c.Builders {
		for _, value := range []string{name, b.Host} {
			if err := c.Policy.CheckHost(value); err != nil {
				return err
			}
		}
		if b.MaxJobs != nil && *b.MaxJobs < 1 {
			return fmt.Errorf("builder %q: max_jobs must be positive", name)
		}
		if err := c.validateFallback(name, b); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateFallback(name string, b Builder) error {
	if b.Fallback != "" {
		other, ok := c.Builders[b.Fallback]
		if !ok {
			return fmt.Errorf("builder %q: unknown fallback %q; register it first or clear it with --fallback=''", name, b.Fallback)
		}
		for _, endpoint := range append([]string{b.Host}, c.Policy.Routes[b.Host]...) {
			if endpoint == other.Host || slices.Contains(c.Policy.Routes[other.Host], endpoint) {
				return fmt.Errorf("builder %q: fallback must use a different SSH host", name)
			}
		}
	}
	return nil
}

func Load(path string) (Config, error) {
	c := Config{Builders: make(map[string]Builder)}
	c.Policy.Autoscaling = Autoscaling{MinQueued: 2, Pressure: "15s", MaxWait: "45s", MaxInstances: 1, Daily: 5}
	dir, err := os.UserConfigDir()
	if err != nil {
		return c, err
	}
	policy := filepath.Join(dir, "nova", "policy.toml")
	if err := decode(policy, &c.Policy); err != nil {
		return c, err
	}
	if c.Policy.Providers == nil {
		c.Policy.Providers = make(map[string]Provider)
	}
	if b := c.Policy.Providers["boat"]; b.BoatClientID == "" && len(b.Create)+len(b.Destroy)+len(b.Check)+len(b.Renew) == 0 {
		c.Policy.Providers["boat"] = NativeBoat(b.IdleTimeout)
	}
	if err := decode(path, &c); err != nil {
		return c, err
	}
	for name, b := range c.Builders {
		b.Routes = c.Policy.Routes[b.Host]
		b.Storage = c.Policy.Storage[name]
		c.Builders[name] = b
	}
	return c, c.validate()
}

func decode(path string, dst any) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(dst); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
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
