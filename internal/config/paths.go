package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// defaultDataRoot selects a user-owned location independent of the launch directory.
func defaultDataRoot() (string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user data directory; set ACADEMIC_SEARCH_DATA_DIR: %w", err)
	}
	return filepath.Join(root, "academic-search"), nil
}

// resolvePaths anchors explicit YAML-relative paths beside that file.
// Without YAML, relative overrides are anchored in the application data directory.
func resolvePaths(cfg *Config, configPath string) error {
	base := ""
	if configPath != "" {
		absolute, err := filepath.Abs(configPath)
		if err != nil {
			return fmt.Errorf("resolve config path: %w", err)
		}
		base = filepath.Dir(absolute)
	}
	if cfg.Paths.DataRoot == "" {
		root, err := defaultDataRoot()
		if err != nil {
			return err
		}
		cfg.Paths.DataRoot = root
	}
	if !filepath.IsAbs(cfg.Paths.DataRoot) {
		if base == "" {
			root, err := defaultDataRoot()
			if err != nil {
				return err
			}
			base = root
		}
		cfg.Paths.DataRoot = filepath.Join(base, cfg.Paths.DataRoot)
	}
	cfg.Paths.DataRoot = filepath.Clean(cfg.Paths.DataRoot)
	if configPath == "" {
		base = cfg.Paths.DataRoot
	}

	if cfg.Paths.DownloadRoot == "" {
		cfg.Paths.DownloadRoot = filepath.Join(cfg.Paths.DataRoot, "downloads")
	}
	if cfg.Database.Path == "" {
		cfg.Database.Path = filepath.Join(cfg.Paths.DataRoot, "academic-search.db")
	}
	for _, target := range []*string{&cfg.Paths.DownloadRoot, &cfg.Database.Path, &cfg.Paths.Venues} {
		if *target == "" {
			continue // Empty venues selects the embedded catalog.
		}
		if !filepath.IsAbs(*target) {
			*target = filepath.Join(base, *target)
		}
		*target = filepath.Clean(*target)
	}
	return nil
}
