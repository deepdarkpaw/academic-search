package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func cleanEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"DATA_DIR", "DOWNLOAD_DIR", "DATABASE_PATH", "VENUES_FILE"} {
		t.Setenv("ACADEMIC_SEARCH_"+name, "")
	}
	for name := range Default().Providers {
		for _, suffix := range []string{"API_KEY", "EMAIL", "TOKEN", "COOKIE", "COOKIE_HOST", "INSTITUTION_TOKEN", "ENABLED"} {
			t.Setenv(strings.ToUpper(name)+"_"+suffix, "")
		}
	}
}

func userDirectory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("AppData", root)
	case "darwin":
		t.Setenv("HOME", root)
		root = filepath.Join(root, "Library", "Application Support")
	case "plan9":
		t.Setenv("home", root)
		root = filepath.Join(root, "lib")
	default:
		t.Setenv("XDG_CONFIG_HOME", root)
	}
	return filepath.Join(root, "academic-search")
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadOverlaysDefaults(t *testing.T) {
	cleanEnvironment(t)
	root := userDirectory(t)
	path := writeConfig(t, "server:\n  name: test-service\ncache:\n  ttl: 2h\n  max_bytes: 1024\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Name != "test-service" || cfg.Cache.TTL != 2*time.Hour {
		t.Fatal("YAML did not override the specified defaults")
	}
	if cfg.Paths.DownloadRoot != filepath.Join(root, "downloads") || cfg.Paths.Venues != "" {
		t.Fatalf("unexpected default paths: %+v", cfg.Paths)
	}
}

func TestProviderYAMLOverlayPreservesOmittedDefaults(t *testing.T) {
	cleanEnvironment(t)
	userDirectory(t)
	path := writeConfig(t, "providers:\n  crossref:\n    timeout: 5s\n  openalex:\n    credential_ref: custom-keyring-ref\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cr := cfg.Providers["crossref"]
	oa := cfg.Providers["openalex"]
	if !cr.Enabled || cr.BaseURL != "https://api.crossref.org" || cr.Timeout != 5*time.Second {
		t.Fatal("partial Crossref overlay lost defaults")
	}
	if !oa.Enabled || oa.BaseURL != "https://api.openalex.org" || oa.CredentialRef != "custom-keyring-ref" {
		t.Fatal("partial OpenAlex overlay lost defaults")
	}
	if !cfg.Providers["arxiv"].Enabled {
		t.Fatal("unmentioned providers lost their defaults")
	}
}

func TestEnvironmentOverridesYAMLAndEnablesOfficialProviders(t *testing.T) {
	cleanEnvironment(t)
	data := t.TempDir()
	papers := t.TempDir()
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", data)
	t.Setenv("ACADEMIC_SEARCH_DOWNLOAD_DIR", papers)
	for _, name := range []string{"OPENALEX", "IEEE", "WOS", "SPRINGER", "SCIENCEDIRECT"} {
		t.Setenv(name+"_API_KEY", "test-"+name+"-key")
	}
	t.Setenv("UNPAYWALL_EMAIL", "reader@research.invalid")
	t.Setenv("SCIENCEDIRECT_INSTITUTION_TOKEN", "test-institution-token")
	t.Setenv("WOS_ENABLED", "false")
	path := writeConfig(t, "paths:\n  data_root: yaml-data\n  download_root: yaml-downloads\nproviders:\n  ieee:\n    enabled: false\n    credential_ref: unused-keyring-ref\n  unpaywall:\n    enabled: false\n    email: old@research.invalid\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paths.DataRoot != filepath.Clean(data) || cfg.Paths.DownloadRoot != filepath.Clean(papers) || cfg.Database.Path != filepath.Join(data, "academic-search.db") {
		t.Fatalf("environment paths=%+v database=%s", cfg.Paths, cfg.Database.Path)
	}
	for _, name := range []string{"openalex", "ieee", "springer", "sciencedirect"} {
		p := cfg.Providers[name]
		if !p.Enabled || p.Credentials.APIKey != "test-"+strings.ToUpper(name)+"-key" || p.BaseURL == "" {
			t.Fatalf("provider %s not configured from environment", name)
		}
	}
	if cfg.Providers["wos"].Enabled {
		t.Fatal("explicit disable did not override auto-enable")
	}
	if p := cfg.Providers["unpaywall"]; !p.Enabled || p.Email != "reader@research.invalid" {
		t.Fatal("Unpaywall environment email did not override YAML")
	}
	if cfg.Providers["sciencedirect"].Credentials.InstitutionToken != "test-institution-token" {
		t.Fatal("institution token was not loaded")
	}
}

func TestDefaultPathsIndependentOfWorkingDirectory(t *testing.T) {
	cleanEnvironment(t)
	root := userDirectory(t)
	t.Chdir(t.TempDir())
	first, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	second, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if first.Paths != second.Paths || first.Database != second.Database {
		t.Fatal("launch directory changed application paths")
	}
	if first.Paths.DataRoot != root || first.Database.Path != filepath.Join(root, "academic-search.db") {
		t.Fatalf("unexpected user paths: %+v %+v", first.Paths, first.Database)
	}
	if !filepath.IsAbs(first.Paths.DownloadRoot) || first.Paths.Venues != "" {
		t.Fatal("defaults still depend on an external relative path")
	}
}

func TestYAMLRelativePathsResolveBesideConfig(t *testing.T) {
	cleanEnvironment(t)
	path := writeConfig(t, "paths:\n  data_root: state\n  download_root: papers\n  venues: journals.yaml\ndatabase:\n  path: db/index.db\n")
	t.Chdir(t.TempDir())
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(path)
	if cfg.Paths.DataRoot != filepath.Join(base, "state") || cfg.Paths.DownloadRoot != filepath.Join(base, "papers") || cfg.Paths.Venues != filepath.Join(base, "journals.yaml") || cfg.Database.Path != filepath.Join(base, "db", "index.db") {
		t.Fatalf("relative paths not resolved beside YAML: %+v %+v", cfg.Paths, cfg.Database)
	}
}

func TestRelativeEnvironmentPathsResolveInUserDataDirectory(t *testing.T) {
	cleanEnvironment(t)
	root := userDirectory(t)
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", "custom-state")
	t.Setenv("ACADEMIC_SEARCH_DOWNLOAD_DIR", "papers")
	t.Setenv("ACADEMIC_SEARCH_DATABASE_PATH", "index.db")
	t.Setenv("ACADEMIC_SEARCH_VENUES_FILE", "journals.yaml")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, "custom-state")
	if cfg.Paths.DataRoot != root || cfg.Paths.DownloadRoot != filepath.Join(root, "papers") || cfg.Database.Path != filepath.Join(root, "index.db") || cfg.Paths.Venues != filepath.Join(root, "journals.yaml") {
		t.Fatalf("unexpected relative environment paths: %+v %+v", cfg.Paths, cfg.Database)
	}
}

func TestExplicitDataDirectoryDoesNotRequireUserHome(t *testing.T) {
	cleanEnvironment(t)
	root := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("home", "")
	t.Setenv("AppData", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", root)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paths.DataRoot != filepath.Clean(root) {
		t.Fatalf("data root=%s", cfg.Paths.DataRoot)
	}
}

func TestEnvironmentSecretsExcludedFromSerializedConfig(t *testing.T) {
	cleanEnvironment(t)
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", t.TempDir())
	t.Setenv("SCIENCEDIRECT_API_KEY", "unique-env-api-secret")
	t.Setenv("SCIENCEDIRECT_INSTITUTION_TOKEN", "unique-env-institution-secret")
	t.Setenv("OPTICA_COOKIE", "unique-env-cookie-secret")
	t.Setenv("IEEE_TOKEN", "unique-env-token-secret")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, marshal := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		raw, err := marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "unique-env-") {
			t.Fatal("runtime credentials appeared in serialized configuration")
		}
	}
}

func TestInvalidEnvironmentBooleanNamesSettingWithoutEchoingValue(t *testing.T) {
	cleanEnvironment(t)
	t.Setenv("IEEE_ENABLED", "not-a-boolean-secret")
	_, err := Load("")
	if err == nil || !strings.Contains(err.Error(), "IEEE_ENABLED") || strings.Contains(err.Error(), "not-a-boolean-secret") {
		t.Fatalf("unexpected boolean error: %v", err)
	}
}

func TestValidateRejectsUnboundedDownload(t *testing.T) {
	cleanEnvironment(t)
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Download.MaxBytes = 0
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "download") {
		t.Fatalf("Validate() accepted zero max_bytes: %v", err)
	}
}
