package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// applyEnvironment accepts settings passed by the MCP client's process launcher.
func applyEnvironment(cfg *Config) error {
	for name, target := range map[string]*string{
		"ACADEMIC_SEARCH_DATA_DIR":      &cfg.Paths.DataRoot,
		"ACADEMIC_SEARCH_DOWNLOAD_DIR":  &cfg.Paths.DownloadRoot,
		"ACADEMIC_SEARCH_DATABASE_PATH": &cfg.Database.Path,
		"ACADEMIC_SEARCH_VENUES_FILE":   &cfg.Paths.Venues,
	} {
		setFromEnvironment(name, target)
	}
	for name, pcfg := range cfg.Providers {
		prefix := strings.ToUpper(name)
		switch name {
		case "openalex", "ieee", "wos", "springer", "sciencedirect":
			if setFromEnvironment(prefix+"_API_KEY", &pcfg.Credentials.APIKey) {
				pcfg.Enabled = true
			}
		}
		if setFromEnvironment(prefix+"_EMAIL", &pcfg.Email) && name == "unpaywall" {
			pcfg.Enabled = true
		}
		setFromEnvironment(prefix+"_TOKEN", &pcfg.Credentials.Token)
		setFromEnvironment(prefix+"_COOKIE", &pcfg.Credentials.Cookie)
		setFromEnvironment(prefix+"_COOKIE_HOST", &pcfg.CookieHost)
		setFromEnvironment(prefix+"_INSTITUTION_TOKEN", &pcfg.Credentials.InstitutionToken)
		if value := strings.TrimSpace(os.Getenv(prefix + "_ENABLED")); value != "" {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("%s_ENABLED must be true or false", prefix)
			}
			pcfg.Enabled = enabled
		}
		cfg.Providers[name] = pcfg
	}
	return nil
}

// setFromEnvironment treats absent and empty launcher entries as unset.
func setFromEnvironment(name string, target *string) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return false
	}
	*target = value
	return true
}
