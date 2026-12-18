// Package config loads and validates service configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config contains service settings and serialization-excluded runtime credentials.
type Config struct {
	Server    ServerConfig              `yaml:"server"`
	Paths     PathsConfig               `yaml:"paths"`
	Database  DatabaseConfig            `yaml:"database"`
	Cache     CacheConfig               `yaml:"cache"`
	Download  DownloadConfig            `yaml:"download"`
	Research  ResearchConfig            `yaml:"research"`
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
	Concurrency int           `yaml:"concurrency"`
	MaxBytes    int64         `yaml:"max_bytes"`
	DoHURL      string        `yaml:"doh_url"`
	Timeout     time.Duration `yaml:"timeout"`
}

// DownloadResolverURL selects an explicit DNS-over-HTTPS resolver for Fake-IP networks.
func (c DownloadConfig) DownloadResolverURL() string {
	if endpoint := os.Getenv("ACADEMIC_SEARCH_DOWNLOAD_DOH_URL"); endpoint != "" {
		return endpoint
	}
	return c.DoHURL
}

// ResearchConfig bounds durable research runs.
type ResearchConfig struct {
	MaxConcurrency     int           `yaml:"max_concurrency"`
	MaxRequestsPerStep int           `yaml:"max_requests_per_step"`
	StepTimeout        time.Duration `yaml:"step_timeout"`
	MaxRecordsPerRun   int           `yaml:"max_records_per_run"`
	MaxQueryVariants   int           `yaml:"max_query_variants"`
	Retention          time.Duration `yaml:"retention"`
}

// ProviderCredentials holds environment-supplied secrets for this process only.
type ProviderCredentials struct {
	APIKey           string
	Token            string
	Cookie           string
	InstitutionToken string
}

// ProviderConfig contains endpoint settings, keyring references, and runtime credentials.
type ProviderConfig struct {
	Credentials         ProviderCredentials `yaml:"-" json:"-"`
	Enabled             bool                `yaml:"enabled"`
	BaseURL             string              `yaml:"base_url"`
	Timeout             time.Duration       `yaml:"timeout"`
	RequestsPerSec      float64             `yaml:"requests_per_second"`
	CredentialRef       string              `yaml:"credential_ref"`
	RefreshTokenRef     string              `yaml:"refresh_token_ref"`
	CookieRef           string              `yaml:"cookie_ref"`
	CookieHost          string              `yaml:"cookie_host"`
	InstitutionTokenRef string              `yaml:"institution_token_ref"`
	Email               string              `yaml:"email"`
	APIVariant          string              `yaml:"api_variant"`
	AccountPlan         string              `yaml:"account_plan"`
	Database            string              `yaml:"database"`
	DailyRequestBudget  int                 `yaml:"daily_request_budget"`
}

// Default returns built-in settings; Load resolves unset paths to user directories.
// An empty venues path selects the embedded journal catalog.
func Default() Config {
	return Config{
		Server:   ServerConfig{Name: "academic-search", Version: "0.4.0"},
		Cache:    CacheConfig{TTL: 24 * time.Hour, MaxBytes: 512 << 20},
		Download: DownloadConfig{Concurrency: 3, MaxBytes: 2 << 30},
		Research: ResearchConfig{
			MaxConcurrency:     6,
			MaxRequestsPerStep: 32,
			StepTimeout:        60 * time.Second,
			MaxRecordsPerRun:   100000,
			MaxQueryVariants:   12,
			Retention:          720 * time.Hour,
		},
		Providers: map[string]ProviderConfig{
			"crossref":      {Enabled: true, BaseURL: "https://api.crossref.org", Timeout: 30 * time.Second, RequestsPerSec: 3},
			"doaj":          {Enabled: true, BaseURL: "https://doaj.org", Timeout: 20 * time.Second, RequestsPerSec: 1},
			"jstage":        {Enabled: true, BaseURL: "https://api.jstage.jst.go.jp", Timeout: 20 * time.Second, RequestsPerSec: 0.5},
			"openalex":      {Enabled: true, BaseURL: "https://api.openalex.org", Timeout: 30 * time.Second, RequestsPerSec: 10},
			"unpaywall":     {Enabled: true, BaseURL: "https://api.unpaywall.org", Timeout: 30 * time.Second, RequestsPerSec: 3},
			"arxiv":         {Enabled: true, BaseURL: "https://export.arxiv.org", Timeout: 30 * time.Second, RequestsPerSec: 1},
			"ieee":          {Enabled: false, BaseURL: "https://ieeexploreapi.ieee.org", Timeout: 30 * time.Second, RequestsPerSec: 2},
			"hplpb":         {Enabled: true, BaseURL: "https://www.hplpb.com.cn", Timeout: 30 * time.Second, RequestsPerSec: 2},
			"cambridge":     {Enabled: true, BaseURL: "https://www.cambridge.org", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
			"optica":        {Enabled: false, BaseURL: "https://opg.optica.org", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
			"opticsjournal": {Enabled: false, BaseURL: "https://www.opticsjournal.net", Timeout: 30 * time.Second, RequestsPerSec: 0.25},
			"sciengine":     {Enabled: false, BaseURL: "https://www.sciengine.com", Timeout: 30 * time.Second, RequestsPerSec: 0.5},
			"wos":           {Enabled: false, BaseURL: "https://api.clarivate.com", Timeout: 30 * time.Second, RequestsPerSec: 2, APIVariant: "starter", Database: "WOS"},
			"springer":      {Enabled: false, BaseURL: "https://api.springernature.com", Timeout: 30 * time.Second, RequestsPerSec: 1, AccountPlan: "basic"},
			"sciencedirect": {Enabled: false, BaseURL: "https://api.elsevier.com", Timeout: 30 * time.Second, RequestsPerSec: 2},
		},
	}
}

// Load applies defaults, optional YAML, then environment overrides and resolves paths.
func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read config: %w", err)
		}
		if err := overlayYAML(&cfg, data); err != nil {
			return Config{}, fmt.Errorf("decode config: %w", err)
		}
	}
	if err := applyEnvironment(&cfg); err != nil {
		return Config{}, err
	}
	if err := resolvePaths(&cfg, path); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// overlayYAML preserves omitted fields inside each provider's map value.
func overlayYAML(cfg *Config, data []byte) error {
	defaults := cfg.Providers
	cfg.Providers = nil
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return err
	}
	var overlay struct {
		Providers map[string]yaml.Node `yaml:"providers"`
	}
	if err := yaml.Unmarshal(data, &overlay); err != nil {
		return err
	}
	cfg.Providers = defaults
	for name, node := range overlay.Providers {
		pcfg := cfg.Providers[name]
		if err := node.Decode(&pcfg); err != nil {
			return fmt.Errorf("provider %s: %w", name, err)
		}
		cfg.Providers[name] = pcfg
	}
	return nil
}

// Validate checks values that could cause unsafe or unbounded runtime behavior.
func (c Config) Validate() error {
	if c.Server.Name == "" {
		return errors.New("server.name is required")
	}
	if c.Paths.DataRoot == "" || c.Paths.DownloadRoot == "" {
		return errors.New("paths.data_root and paths.download_root are required")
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
	if c.Research.MaxConcurrency < 1 || c.Research.MaxRequestsPerStep < 1 || c.Research.StepTimeout <= 0 || c.Research.MaxRecordsPerRun < 1 || c.Research.MaxQueryVariants < 1 || c.Research.Retention <= 0 {
		return errors.New("research concurrency, step budget, record limit, query variants, and retention must be positive")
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
