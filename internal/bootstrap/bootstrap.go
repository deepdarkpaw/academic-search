// Package bootstrap assembles storage, providers, download manager, app service,
// and MCP server into a runnable runtime.
package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"sync"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/app"
	"academic-search/internal/config"
	"academic-search/internal/domain"
	"academic-search/internal/download"
	"academic-search/internal/logging"
	"academic-search/internal/mcpserver"
	"academic-search/internal/provider"
	"academic-search/internal/provider/arxiv"
	"academic-search/internal/provider/cambridge"
	"academic-search/internal/provider/crossref"
	"academic-search/internal/provider/doaj"
	"academic-search/internal/provider/hplpb"
	"academic-search/internal/provider/ieee"
	"academic-search/internal/provider/jstage"
	"academic-search/internal/provider/openalex"
	"academic-search/internal/provider/optica"
	"academic-search/internal/provider/sciencedirect"
	"academic-search/internal/provider/sciengine"
	"academic-search/internal/provider/springer"
	"academic-search/internal/provider/unpaywall"
	"academic-search/internal/provider/wos"
	"academic-search/internal/secret"
	"academic-search/internal/storage"
	"academic-search/internal/venue"

	"github.com/mark3labs/mcp-go/server"
	"golang.org/x/time/rate"
)

// Runtime owns long-lived process resources and the MCP server.
type Runtime struct {
	Server *server.MCPServer

	storage    *storage.Store
	downloader *download.Manager
	closeOnce  sync.Once
	closeErr   error
}

// Build assembles configuration into a ready Runtime.
// On failure, any acquired resources are closed before returning.
func Build(ctx context.Context, cfg config.Config, logger *slog.Logger) (*Runtime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = logging.New(nil, slog.LevelInfo)
	}

	rt := &Runtime{}
	fail := func(err error) (*Runtime, error) {
		_ = rt.Close()
		return nil, err
	}

	venues, err := venue.Load(cfg.Paths.Venues)
	if err != nil {
		return fail(fmt.Errorf("load venues: %w", err))
	}

	store, err := storage.Open(cfg.Database.Path, cfg.Cache.MaxBytes)
	if err != nil {
		return fail(fmt.Errorf("open storage: %w", err))
	}
	rt.storage = store
	if _, err := store.Cleanup(ctx, time.Now().UTC()); err != nil {
		return fail(fmt.Errorf("storage cleanup: %w", err))
	}

	// Construction only; missing/unsupported keyring must not kill the service.
	keyStore, err := secret.NewKeyring(cfg.Server.Name)
	if err != nil {
		return fail(fmt.Errorf("create keyring store: %w", err))
	}

	userAgent := strings.TrimSpace(cfg.Server.Name) + "/" + strings.TrimSpace(cfg.Server.Version)
	built, err := buildProviders(ctx, cfg, keyStore, userAgent, logger)
	if err != nil {
		return fail(err)
	}
	if len(built.searchers) == 0 {
		return fail(fmt.Errorf("no search providers available"))
	}

	limiters := map[domain.Provider]*rate.Limiter{}
	for name, pcfg := range cfg.Providers {
		if pcfg.RequestsPerSec <= 0 {
			continue
		}
		limiters[domain.Provider(name)] = rate.NewLimiter(rate.Limit(pcfg.RequestsPerSec), 1)
	}
	executor := provider.NewExecutor(cfg.Research.MaxConcurrency, limiters)

	authorizer := access.NewHTTPAuthorizer(built.auth)
	mgr, err := download.New(download.Config{
		Root:        cfg.Paths.DownloadRoot,
		DoHURL:      cfg.Download.DownloadResolverURL(),
		Timeout:     cfg.Download.Timeout,
		MaxBytes:    cfg.Download.MaxBytes,
		Concurrency: cfg.Download.Concurrency,
		MaxRetries:  4,
		UserAgent:   userAgent,
		Limiters:    limiters,
		Authorizer:  authorizer,
	}, nil, store, nil)
	if err != nil {
		return fail(fmt.Errorf("create download manager: %w", err))
	}
	rt.downloader = mgr

	recovered, err := mgr.Recover(ctx)
	if err != nil {
		return fail(fmt.Errorf("recover downloads: %w", err))
	}
	if n := len(recovered); n > 0 {
		logger.Info("download recovery complete", "recovered", n)
	}

	svc, err := app.New(app.Options{
		Venues:          venues,
		Searchers:       built.searchers,
		DOIResolvers:    built.detailers,
		FullTextFinders: built.finders,
		OpenAlex:        built.openAlex,
		DOAJ:            built.doaj,
		IEEE:            built.ieee,
		ArXiv:           built.arXiv,
		Cache:           store,
		CacheTTL:        cfg.Cache.TTL,
		Downloader:      mgr,
		PDFResolver:     mgr,
		Credentials:     built.credentials,
		Statuses:        built.statuses,
		Executor:        executor,
		Research:        store,
		ResearchConfig:  cfg.Research,
	})
	if err != nil {
		return fail(fmt.Errorf("create app service: %w", err))
	}

	mcpServer, err := mcpserver.New(cfg.Server.Name, cfg.Server.Version, svc)
	if err != nil {
		return fail(fmt.Errorf("create mcp server: %w", err))
	}
	rt.Server = mcpServer
	return rt, nil
}

// Close releases downloader then storage. It is idempotent.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		var first error
		if r.downloader != nil {
			if err := r.downloader.Close(); err != nil && first == nil {
				first = err
			}
		}
		if r.storage != nil {
			if err := r.storage.Close(); err != nil && first == nil {
				first = err
			}
		}
		r.closeErr = first
	})
	return r.closeErr
}

type providerBundle struct {
	searchers   []provider.Searcher
	detailers   []provider.Detailer
	finders     []provider.FullTextFinder
	openAlex    app.WorkIDGetter
	doaj        app.WorkIDGetter
	ieee        app.IEEEGetter
	arXiv       app.ArXivGetter
	credentials access.Credentials
	auth        map[domain.Provider]access.ProviderAuth
	statuses    []app.ProviderStatus
}

type resolvedSecrets struct {
	apiKey    string
	token     string
	cookie    string
	instToken string
	missing   []string
	message   string
}

func buildProviders(ctx context.Context, cfg config.Config, store secret.Store, userAgent string, logger *slog.Logger) (providerBundle, error) {
	out := providerBundle{
		credentials: access.Credentials{},
		auth:        map[domain.Provider]access.ProviderAuth{},
	}

	// Stable provider order for statuses.
	names := []string{
		"arxiv",
		"cambridge",
		"crossref",
		"doaj",
		"hplpb",
		"ieee",
		"jstage",
		"openalex",
		"opticsjournal",
		"optica",
		"sciengine",
		"sciencedirect",
		"springer",
		"unpaywall",
		"wos",
	}
	// Include any extra configured providers after known order.
	seen := map[string]struct{}{}
	for _, n := range names {
		seen[n] = struct{}{}
	}
	for n := range cfg.Providers {
		if _, ok := seen[n]; !ok {
			names = append(names, n)
		}
	}

	for _, name := range names {
		pcfg, ok := cfg.Providers[name]
		if !ok {
			// Still emit a disabled status for known optional providers missing from overlay.
			if isKnownProvider(name) {
				out.statuses = append(out.statuses, app.ProviderStatus{
					Provider: domain.Provider(name),
					Enabled:  false,
					Message:  "not configured",
				})
			}
			continue
		}

		status, err := registerProvider(ctx, name, pcfg, store, userAgent, &out)
		if err != nil {
			return providerBundle{}, err
		}
		out.statuses = append(out.statuses, status)
		_ = logger // reserved for non-secret diagnostics if needed later
	}
	return out, nil
}

func isKnownProvider(name string) bool {
	switch domain.Provider(name) {
	case domain.ProviderCrossref, domain.ProviderOpenAlex, domain.ProviderUnpaywall,
		domain.ProviderIEEE, domain.ProviderArXiv, domain.ProviderOptica,
		domain.ProviderCambridge, domain.ProviderOpticsJournal, domain.ProviderHPLPB,
		domain.ProviderSciEngine, domain.ProviderWOS, domain.ProviderSpringer,
		domain.ProviderScienceDirect, domain.ProviderDOAJ, domain.ProviderJStage:
		return true
	default:
		return false
	}
}

func registerProvider(
	ctx context.Context,
	name string,
	pcfg config.ProviderConfig,
	store secret.Store,
	userAgent string,
	out *providerBundle,
) (app.ProviderStatus, error) {
	providerName := domain.Provider(name)
	status := app.ProviderStatus{
		Provider:     providerName,
		Enabled:      pcfg.Enabled,
		Experimental: isExperimental(providerName),
	}

	// OpticsJournal has no Searcher/DOI interface for app wiring.
	if providerName == domain.ProviderOpticsJournal {
		status.Enabled = false
		status.Message = "detail parser available; default-off (no search/DOI interface)"
		return status, nil
	}

	secrets := resolveSecrets(ctx, store, pcfg)
	if len(secrets.missing) > 0 {
		status.MissingCredentials = append([]string(nil), secrets.missing...)
	}
	if secrets.message != "" {
		status.Message = secrets.message
	}

	// Populate credentials/auth material without logging values.
	auth := access.ProviderAuth{
		APIKey:           secrets.apiKey,
		APIKeyQueryKey:   apiKeyQueryKey(providerName),
		APIKeyHeader:     apiKeyHeader(providerName),
		Token:            secrets.token,
		Cookie:           secrets.cookie,
		InstitutionToken: secrets.instToken,
		APIKeyHost:       allowedHost(pcfg.BaseURL),
		TokenHost:        allowedHost(pcfg.BaseURL),
		CookieHost:       configuredCookieHost(pcfg),
		InstitutionHost:  allowedHost(pcfg.BaseURL),
	}
	out.auth[providerName] = auth
	out.credentials[providerName] = credentialFlags(secrets)

	if !pcfg.Enabled {
		if status.Message == "" {
			status.Message = "disabled"
		}
		return status, nil
	}

	httpClient := &http.Client{Timeout: pcfg.Timeout}

	switch providerName {
	case domain.ProviderDOAJ:
		client, err := doaj.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.doaj = client
		status.Message = "public OA index; select matching journals or request doaj explicitly"

	case domain.ProviderJStage:
		client, err := jstage.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		status.Message = "J-STAGE WebAPI; select matching journals or request jstage explicitly; no OA-only filter"

	case domain.ProviderCrossref:
		client, err := crossref.New(pcfg.BaseURL, httpClient, userAgent, pcfg.Email)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)

	case domain.ProviderOpenAlex:
		client, err := openalex.New(pcfg.BaseURL, httpClient, userAgent, secrets.apiKey)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)
		out.openAlex = client
		if secrets.apiKey == "" && refConfigured(pcfg.CredentialRef) {
			// Optional key; keep enabled with missing note already set.
			if status.Message == "" {
				status.Message = "operating without API key"
			}
		}

	case domain.ProviderUnpaywall:
		email := strings.TrimSpace(pcfg.Email)
		if !isRealEmail(email) {
			status.Enabled = false
			status.MissingCredentials = uniqueStrings(append(status.MissingCredentials, "email"))
			status.Message = "missing email"
			return status, nil
		}
		client, err := unpaywall.New(pcfg.BaseURL, httpClient, userAgent, email)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.finders = append(out.finders, client)

	case domain.ProviderArXiv:
		client, err := arxiv.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)
		out.arXiv = client

	case domain.ProviderIEEE:
		if secrets.apiKey == "" {
			status.Enabled = false
			status.MissingCredentials = uniqueStrings(append(status.MissingCredentials, "api_key"))
			if status.Message == "" {
				status.Message = "missing credentials"
			}
			return status, nil
		}
		client, err := ieee.New(pcfg.BaseURL, httpClient, userAgent, secrets.apiKey)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.ieee = client

	case domain.ProviderHPLPB:
		client, err := hplpb.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)

	case domain.ProviderCambridge:
		client, err := cambridge.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)

	case domain.ProviderOptica:
		// Experimental: only when enabled (already gated above).
		client, err := optica.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)

	case domain.ProviderSciEngine:
		client, err := sciengine.New(pcfg.BaseURL, httpClient, userAgent)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)

	case domain.ProviderWOS:
		if secrets.apiKey == "" {
			status.Enabled = false
			status.MissingCredentials = uniqueStrings(append(status.MissingCredentials, "api_key"))
			status.Message = "missing credentials"
			return status, nil
		}
		client, err := wos.New(pcfg.BaseURL, httpClient, userAgent, secrets.apiKey, pcfg.Database)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		out.detailers = append(out.detailers, client)

	case domain.ProviderSpringer:
		if secrets.apiKey == "" {
			status.Enabled = false
			status.MissingCredentials = uniqueStrings(append(status.MissingCredentials, "api_key"))
			status.Message = "missing credentials"
			return status, nil
		}
		client, err := springer.New(pcfg.BaseURL, httpClient, userAgent, secrets.apiKey, pcfg.AccountPlan)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		// FindFullText on this adapter repeats GetByDOI, including its candidates.
		out.detailers = append(out.detailers, client)

	case domain.ProviderScienceDirect:
		if secrets.apiKey == "" {
			status.Enabled = false
			status.MissingCredentials = uniqueStrings(append(status.MissingCredentials, "api_key"))
			status.Message = "missing credentials"
			return status, nil
		}
		client, err := sciencedirect.New(pcfg.BaseURL, httpClient, userAgent, secrets.apiKey, secrets.instToken)
		if err != nil {
			return disabledStatus(status, "constructor failed"), nil
		}
		out.searchers = append(out.searchers, client)
		// FindFullText on this adapter repeats GetByDOI, including its candidates.
		out.detailers = append(out.detailers, client)

	default:
		status.Enabled = false
		status.Message = "unknown provider"
	}

	return status, nil
}

func disabledStatus(base app.ProviderStatus, message string) app.ProviderStatus {
	base.Enabled = false
	if base.Message == "" {
		base.Message = message
	}
	return base
}

func isExperimental(p domain.Provider) bool {
	switch p {
	case domain.ProviderOptica, domain.ProviderSciEngine:
		return true
	default:
		return false
	}
}

func apiKeyQueryKey(p domain.Provider) string {
	switch p {
	case domain.ProviderOpenAlex, domain.ProviderSpringer:
		return "api_key"
	case domain.ProviderIEEE:
		return "apikey"
	default:
		return "apikey"
	}
}

func apiKeyHeader(p domain.Provider) string {
	switch p {
	case domain.ProviderWOS:
		return "X-ApiKey"
	case domain.ProviderScienceDirect:
		return "X-ELS-APIKey"
	default:
		return ""
	}
}

func allowedHost(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed == nil {
		return ""
	}
	return parsed.Host
}

func configuredCookieHost(cfg config.ProviderConfig) string {
	if host := strings.TrimSpace(cfg.CookieHost); host != "" {
		return host
	}
	return allowedHost(cfg.BaseURL)
}

func resolveSecrets(ctx context.Context, store secret.Store, pcfg config.ProviderConfig) resolvedSecrets {
	var out resolvedSecrets
	var notes []string

	load := func(value, ref, label string) (string, bool) {
		if value = strings.TrimSpace(value); value != "" {
			return value, true
		}
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return "", false
		}
		value, found, err := store.Get(ctx, ref)
		if err != nil {
			// Unsupported platform / storage error: keep service running.
			notes = append(notes, label+" unavailable")
			out.missing = append(out.missing, label)
			return "", false
		}
		if !found || strings.TrimSpace(value) == "" {
			out.missing = append(out.missing, label)
			return "", false
		}
		return value, true
	}

	if v, ok := load(pcfg.Credentials.APIKey, pcfg.CredentialRef, "api_key"); ok {
		out.apiKey = v
	}
	if v, ok := load(pcfg.Credentials.Token, pcfg.RefreshTokenRef, "token"); ok {
		out.token = v
	}
	if v, ok := load(pcfg.Credentials.Cookie, pcfg.CookieRef, "cookie"); ok {
		out.cookie = v
	}
	if v, ok := load(pcfg.Credentials.InstitutionToken, pcfg.InstitutionTokenRef, "institution_token"); ok {
		out.instToken = v
	}
	if len(out.missing) > 0 {
		out.message = "missing credentials"
	}
	if len(notes) > 0 && out.message == "" {
		out.message = strings.Join(uniqueStrings(notes), "; ")
	} else if len(notes) > 0 {
		out.message = out.message + "; " + strings.Join(uniqueStrings(notes), "; ")
	}
	return out
}

func credentialFlags(s resolvedSecrets) map[domain.AuthRequirement]bool {
	flags := map[domain.AuthRequirement]bool{}
	if strings.TrimSpace(s.apiKey) != "" {
		flags[domain.AuthAPIKey] = true
	}
	if strings.TrimSpace(s.token) != "" {
		flags[domain.AuthToken] = true
	}
	if strings.TrimSpace(s.cookie) != "" {
		flags[domain.AuthCookie] = true
	}
	if strings.TrimSpace(s.instToken) != "" {
		flags[domain.AuthInstitutionToken] = true
	}
	return flags
}

func refConfigured(ref string) bool {
	return strings.TrimSpace(ref) != ""
}

func isRealEmail(email string) bool {
	email = strings.TrimSpace(email)
	if email == "" {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr == nil {
		return false
	}
	normalized := strings.ToLower(strings.TrimSpace(addr.Address))
	if normalized == "" {
		return false
	}
	// Documented placeholders must be replaced before Unpaywall is enabled.
	if strings.HasSuffix(normalized, "@example.com") ||
		strings.HasSuffix(normalized, "@example.org") ||
		strings.HasSuffix(normalized, "@example.net") ||
		normalized == "researcher@example.com" {
		return false
	}
	return true
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
