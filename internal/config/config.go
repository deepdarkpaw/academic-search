// Package config loads and validates service configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the complete non-secret service configuration.
type Config struct {
	Server    ServerConfig              `yaml:"server"`
	Paths     PathsConfig               `yaml:"paths"`
	Database  DatabaseConfig            `yaml:"database"`
	Cache     CacheConfig               `yaml:"cache"`
	Download  DownloadConfig            `yaml:"download"`
	Providers map[string]ProviderConfig `yaml:"providers"`
}

type ServerConfig struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type PathsConfig struct {
	DataRoot     string `yaml:"data_root"`
	DownloadRoot string `yaml:"download_root"`
	Venues       string `yaml:"venues"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type CacheConfig struct {
	TTL      time.Duration `yaml:"ttl"`
	MaxBytes int64         `yaml:"max_bytes"`
}

type DownloadConfig struct {
	Concurrency int   `yaml:"concurrency"`
	MaxBytes    int64 `yaml:"max_bytes"`
}

// ProviderConfig contains public endpoint settings and references to secrets.
type ProviderConfig struct {
	Enabled         bool          `yaml:"enabled"`
	BaseURL         string        `yaml:"base_url"`
	Timeout         time.Duration `yaml:"timeout"`
	RequestsPerSec  float64       `yaml:"requests_per_second"`
	CredentialRef   string        `yaml:"credential_ref"`
	RefreshTokenRef string        `yaml:"refresh_token_ref"`
	CookieRef       string        `yaml:"cookie_ref"`
	CookieHost      string        `yaml:"cookie_host"`
	Email           string        `yaml:"email"`
}

// Default returns conservative local defaults.
func Default() Config {
	return Config{
		Server: ServerConfig{Name: "academic-search", Version: "dev"},
		Paths: PathsConfig{
			DataRoot:     "data",
			DownloadRoot: "downloads",
			Venues:       filepath.Join("configs", "venues.yaml"),
		},
		Database: DatabaseConfig{Path: filepath.Join("data", "academic-search.db")},
		Cache:    CacheConfig{TTL: 24 * time.Hour, MaxBytes: 512 << 20},
		Download: DownloadConfig{Concurrency: 3, MaxBytes: 2 << 30},
		Providers: map[string]ProviderConfig{
			"crossref":      {Enabled: true, BaseURL: "https://api.crossref.org", Timeout: 30 * time.Second, RequestsPerSec: 3},
			"openalex":      {Enabled: true, BaseURL: "https://api.openalex.org", Timeout: 30 * time.Second, RequestsPerSec: 10},
			"unpaywall":     {Enabled: true, BaseURL: "https://api.unpaywall.org", Timeout: 30 * time.Second, RequestsPerSec: 3},
			"arxiv":         {Enabled: true, BaseURL: "https://export.arxiv.org", Timeout: 30 * time.Second, RequestsPerSec: 1},
			"ieee":          {Enabled: false, BaseURL: "https://ieeexploreapi.ieee.org", Timeout: 30 * time.Second, RequestsPerSec: 2},
			"hplpb":         {Enabled: true, BaseURL: "https://www.hplpb.com.cn", Timeout: 30 * time.Second, RequestsPerSec: 2},
			"cambridge":     {Enabled: true, BaseURL: "https://www.cambridge.org", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
			"optica":        {Enabled: false, BaseURL: "https://opg.optica.org", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
			"opticsjournal": {Enabled: false, BaseURL: "https://www.opticsjournal.net", Timeout: 30 * time.Second, RequestsPerSec: 0.25},
			"sciengine":     {Enabled: false, BaseURL: "https://www.sciengine.com", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
		},
	}
}

// Load overlays a YAML file onto defaults. An empty path returns defaults.
func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, cfg.Validate()
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks values that could cause unsafe or unbounded runtime behavior.
func (c Config) Validate() error {
	if c.Server.Name == "" {
		return errors.New("server.name is required")
	}
	if c.Paths.DataRoot == "" || c.Paths.DownloadRoot == "" || c.Paths.Venues == "" {
		return errors.New("paths.data_root, paths.download_root, and paths.venues are required")
	}
	if c.Database.Path == "" {
		return errors.New("database.path is required")
	}
	if c.Cache.TTL <= 0 || c.Cache.MaxBytes <= 0 {
		return errors.New("cache.ttl and cache.max_bytes must be positive")
	}
	if c.Download.Concurrency < 1 || c.Download.MaxBytes <= 0 {
		return errors.New("download.concurrency and download.max_bytes must be positive")
	}
	for name, provider := range c.Providers {
		if !provider.Enabled {
			continue
		}
		if provider.BaseURL == "" || provider.Timeout <= 0 || provider.RequestsPerSec <= 0 {
			return fmt.Errorf("enabled provider %q has invalid endpoint, timeout, or rate", name)
		}
	}
	return nil
}
