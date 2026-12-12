// Package config loads the optional TOML configuration file.
//
// Precedence is flags > environment > file > built-in defaults, and that order
// is enforced by the caller: this package only reports what the file said, so
// there is exactly one place that decides who wins.
package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
)

// Share is one directory exposed to peers.
type Share struct {
	// ID is the resource id peers grant access to.
	ID string `toml:"id"`
	// Path is the local directory.
	Path string `toml:"path"`
	// Title is a human label shown in manifests.
	Title string `toml:"title"`
	// Visibility is "peers", "granted" or "hidden".
	Visibility string `toml:"visibility"`
}

// Config mirrors the file.
type Config struct {
	DataDir string `toml:"data_dir"`
	Listen  string `toml:"listen"`
	Console string `toml:"console"`
	// Advertise is what invites tell joiners to dial; needed when listening
	// on 0.0.0.0 or behind a port mapping.
	Advertise []string `toml:"advertise"`
	Shares    []Share  `toml:"share"`
}

// Load reads path. A missing file is only an error when required is true;
// otherwise an empty Config is returned, because most users never write one.
func Load(path string, required bool) (*Config, error) {
	cfg := &Config{}
	if path == "" {
		if required {
			return nil, errors.New("config: a path is required")
		}
		return cfg, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) && !required {
			return cfg, nil
		}
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if _, err := toml.DecodeFile(path, cfg); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return cfg, nil
}

// Validate rejects configurations that would otherwise fail later, at a point
// where the error message can still name the file.
func (c *Config) Validate() error {
	seen := map[string]bool{}
	for i, s := range c.Shares {
		if s.ID == "" {
			return fmt.Errorf("share %d has no id", i)
		}
		if s.Path == "" {
			return fmt.Errorf("share %q has no path", s.ID)
		}
		if seen[s.ID] {
			return fmt.Errorf("share id %q is used twice", s.ID)
		}
		seen[s.ID] = true

		switch s.Visibility {
		case "", "peers", "granted", "hidden":
		default:
			return fmt.Errorf("share %q has unknown visibility %q", s.ID, s.Visibility)
		}
	}
	return nil
}
