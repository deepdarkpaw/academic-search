package bootstrap

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/config"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/secret"
)

func TestEnvironmentCredentialsTakePrecedenceOverKeyring(t *testing.T) {
	ctx := context.Background()
	store := secret.NewMemory()
	if err := store.Set(ctx, "api-ref", "keyring-api-key"); err != nil {
		t.Fatal(err)
	}
	cfg := config.ProviderConfig{
		CredentialRef: "api-ref", RefreshTokenRef: "missing-token-ref",
		CookieRef: "missing-cookie-ref", InstitutionTokenRef: "missing-institution-ref",
		Credentials: config.ProviderCredentials{
			APIKey: "env-api-key", Token: "env-token", Cookie: "env-cookie", InstitutionToken: "env-institution",
		},
	}
	got := resolveSecrets(ctx, store, cfg)
	if got.apiKey != "env-api-key" || got.token != "env-token" || got.cookie != "env-cookie" || got.instToken != "env-institution" {
		t.Fatal("runtime credentials did not take precedence")
	}
	if len(got.missing) != 0 || got.message != "" {
		t.Fatal("unused keyring references were still resolved")
	}
	cfg.Credentials = config.ProviderCredentials{}
	cfg.RefreshTokenRef, cfg.CookieRef, cfg.InstitutionTokenRef = "", "", ""
	got = resolveSecrets(ctx, store, cfg)
	if got.apiKey != "keyring-api-key" {
		t.Fatal("explicit keyring configuration no longer works")
	}
}

func TestEnvironmentAPIKeyReachesProviderRequest(t *testing.T) {
	t.Setenv("ACADEMIC_SEARCH_DATA_DIR", t.TempDir())
	t.Setenv("IEEE_API_KEY", "env-ieee-test-key")
	t.Setenv("IEEE_ENABLED", "true")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	var receivedKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedKey = r.URL.Query().Get("apikey")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_records":0,"articles":[]}`)
	}))
	defer srv.Close()
	for name, pcfg := range cfg.Providers {
		pcfg.Enabled = name == "ieee"
		pcfg.CredentialRef, pcfg.RefreshTokenRef, pcfg.CookieRef, pcfg.InstitutionTokenRef = "", "", "", ""
		if name == "ieee" {
			pcfg.BaseURL = srv.URL
		}
		cfg.Providers[name] = pcfg
	}
	bundle, err := buildProviders(context.Background(), cfg, secret.NewMemory(), "env-test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.searchers) != 1 || bundle.searchers[0].Name() != domain.ProviderIEEE {
		t.Fatal("IEEE provider not enabled from environment")
	}
	if _, err := bundle.searchers[0].Search(context.Background(), provider.SearchRequest{Query: "laser"}); err != nil {
		t.Fatal(err)
	}
	if receivedKey != "env-ieee-test-key" {
		t.Fatal("environment API key was not sent to the provider")
	}
	if !bundle.credentials.Has(domain.ProviderIEEE, domain.AuthAPIKey) {
		t.Fatal("environment API key not available to the download layer")
	}
}
