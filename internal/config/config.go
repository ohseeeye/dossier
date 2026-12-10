package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultBaseURL is the default hosted dossier viewer URL printed after push.
	DefaultBaseURL = "https://dossier.ohseeeye.com"

	EnvConfig          = "DOSSIER_CONFIG"
	EnvDefaultRepo     = "DOSSIER_DEFAULT_REPO"
	EnvDefaultRegistry = "DOSSIER_DEFAULT_REGISTRY"
	EnvBaseURL         = "DOSSIER_BASE_URL"
)

// Config stores user-level CLI defaults in ~/.config/dossier/config.json.
type Config struct {
	DefaultRepo     string `json:"default_repo,omitempty"`
	DefaultRegistry string `json:"default_registry,omitempty"`
	BaseURL         string `json:"base_url,omitempty"`
}

// Resolved holds effective values and where each value came from.
type Resolved struct {
	ConfigPath            string
	DefaultRepo           string
	DefaultRepoSource     string
	DefaultRegistry       string
	DefaultRegistrySource string
	BaseURL               string
	BaseURLSource         string
}

// Path returns the config file location:
// DOSSIER_CONFIG > $XDG_CONFIG_HOME/dossier/config.json > ~/.config/dossier/config.json.
func Path() (string, error) {
	if p := strings.TrimSpace(os.Getenv(EnvConfig)); p != "" {
		return p, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "dossier", "config.json"), nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "dossier", "config.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determine config directory: %w", err)
	}
	return filepath.Join(dir, "dossier", "config.json"), nil
}

// Load reads the config file if it exists. A missing file returns an empty Config and nil error.
func Load() (Config, string, error) {
	p, err := Path()
	if err != nil {
		return Config{}, "", err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, p, nil
		}
		return Config{}, p, fmt.Errorf("read config %q: %w", p, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, p, fmt.Errorf("parse config %q: %w", p, err)
	}
	return cfg, p, nil
}

// Save writes cfg to the config file, creating parent directories if needed.
func Save(cfg Config) (string, error) {
	p, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return p, fmt.Errorf("create config directory: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return p, err
	}
	data = append(data, '\n')
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return p, fmt.Errorf("write config %q: %w", p, err)
	}
	return p, nil
}

// Resolve computes effective settings with precedence:
// ENV > config file > built-in defaults.
func Resolve() (Resolved, error) {
	cfg, p, err := Load()
	if err != nil {
		return Resolved{}, err
	}

	res := Resolved{
		ConfigPath: p,
	}

	if v, ok := os.LookupEnv(EnvDefaultRepo); ok && strings.TrimSpace(v) != "" {
		res.DefaultRepo = strings.TrimSpace(v)
		res.DefaultRepoSource = "env (" + EnvDefaultRepo + ")"
	} else if strings.TrimSpace(cfg.DefaultRepo) != "" {
		res.DefaultRepo = strings.TrimSpace(cfg.DefaultRepo)
		res.DefaultRepoSource = "config"
	} else {
		res.DefaultRepoSource = "unset"
	}

	if v, ok := os.LookupEnv(EnvDefaultRegistry); ok && strings.TrimSpace(v) != "" {
		res.DefaultRegistry = strings.TrimRight(strings.TrimSpace(v), "/")
		res.DefaultRegistrySource = "env (" + EnvDefaultRegistry + ")"
	} else if strings.TrimSpace(cfg.DefaultRegistry) != "" {
		res.DefaultRegistry = strings.TrimRight(strings.TrimSpace(cfg.DefaultRegistry), "/")
		res.DefaultRegistrySource = "config"
	} else {
		res.DefaultRegistry = "docker.io"
		res.DefaultRegistrySource = "default"
	}

	if v, ok := os.LookupEnv(EnvBaseURL); ok {
		res.BaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
		res.BaseURLSource = "env (" + EnvBaseURL + ")"
	} else if strings.TrimSpace(cfg.BaseURL) != "" {
		res.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
		res.BaseURLSource = "config"
	} else {
		res.BaseURL = DefaultBaseURL
		res.BaseURLSource = "default"
	}

	return res, nil
}

// NormalizeKey maps both kebab-case and snake_case config keys to canonical names.
func NormalizeKey(k string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "default-repo", "default_repo", "repo":
		return "default-repo", nil
	case "default-registry", "default_registry", "registry":
		return "default-registry", nil
	case "base-url", "base_url", "baseurl":
		return "base-url", nil
	default:
		return "", fmt.Errorf("unknown config key %q (valid keys: default-repo, default-registry, base-url)", k)
	}
}

// Set updates a single key on cfg with basic validation.
func (c *Config) Set(key, value string) error {
	canon, err := NormalizeKey(key)
	if err != nil {
		return err
	}
	val := strings.TrimSpace(value)
	switch canon {
	case "default-repo":
		c.DefaultRepo = strings.Trim(val, "/")
	case "default-registry":
		c.DefaultRegistry = strings.TrimRight(val, "/")
	case "base-url":
		if val != "" {
			u, err := url.Parse(val)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("base-url must be a valid http(s) URL (e.g. %s)", DefaultBaseURL)
			}
			val = strings.TrimRight(val, "/")
		}
		c.BaseURL = val
	}
	return nil
}

// Unset clears a single key on cfg.
func (c *Config) Unset(key string) error {
	return c.Set(key, "")
}
