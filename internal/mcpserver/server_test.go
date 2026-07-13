package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/app"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/venue"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

func testRegistry(t *testing.T) *venue.Registry {
	t.Helper()
	reg, err := venue.New([]domain.Venue{
		{
			ID: "optics-letters", Name: "Optics Letters", ISSNs: []string{"0146-9592", "1539-4794"},
			Publisher: "Optica", Platforms: []string{"optica"}, Target: true,
		},
		{
			ID: "ieee-jqe", Name: "IEEE Journal of Quantum Electronics", ISSNs: []string{"0018-9197"},
			Publisher: "IEEE", Platforms: []string{"ieee-xplore"}, Target: true,
		},
	})
	if err != nil {
		t.Fatalf("venue registry: %v", err)
	}
	return reg
}

type fakeSearcher struct {
	name  domain.Provider
	fn    func(context.Context, provider.SearchRequest) (provider.SearchPage, error)
	calls atomic.Int32
}

func (f *fakeSearcher) Name() domain.Provider { return f.name }
func (f *fakeSearcher) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(ctx, req)
	}
	return provider.SearchPage{}, nil
}

type fakeDetailer struct {
	name domain.Provider
	fn   func(context.Context, string) (domain.Work, error)
}

func (f *fakeDetailer) Name() domain.Provider { return f.name }
func (f *fakeDetailer) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, doi)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

type fakeFinder struct {
	name domain.Provider
	fn   func(context.Context, string) ([]domain.FullTextCandidate, error)
}

func (f *fakeFinder) Name() domain.Provider { return f.name }
func (f *fakeFinder) FindFullText(ctx context.Context, doi string) ([]domain.FullTextCandidate, error) {
	if f.fn != nil {
		return f.fn(ctx, doi)
	}
	return nil, nil
}

type fakeDownloader struct {
	fn       func(context.Context, string, domain.FullTextCandidate, string, access.Credentials) (domain.DownloadRecord, error)
	lastName string
	mu       sync.Mutex
}

func (d *fakeDownloader) Download(ctx context.Context, workID string, c domain.FullTextCandidate, filename string, creds access.Credentials) (domain.DownloadRecord, error) {
	d.mu.Lock()
	d.lastName = filename
	d.mu.Unlock()
	if d.fn != nil {
		return d.fn(ctx, workID, c, filename, creds)
	}
	return domain.DownloadRecord{
		ID:           "dl-1",
		WorkID:       workID,
		Status:       domain.DownloadCompleted,
		CandidateURL: c.URL,
		FinalPath:    "papers/sample.pdf",
		UpdatedAt:    time.Unix(1, 0).UTC(),
	}, nil
}

func baseService(t *testing.T, opts app.Options) *app.Service {
	t.Helper()
	if opts.Venues == nil {
		opts.Venues = testRegistry(t)
	}
	if len(opts.Searchers) == 0 {
		opts.Searchers = []provider.Searcher{&fakeSearcher{name: domain.ProviderCrossref}}
	}
	if opts.Downloader == nil {
		opts.Downloader = &fakeDownloader{}
	}
	svc, err := app.New(opts)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	return svc
}

func startInProcess(t *testing.T, svc *app.Service) *client.Client {
	t.Helper()
	srv, err := New("academic-search-test", "0.0.1", svc)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c, err := client.NewInProcessClient(srv)
	if err != nil {
		t.Fatalf("NewInProcessClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "test-client", Version: "1.0.0"}
	if _, err := c.Initialize(t.Context(), initReq); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return c
}

func callTool(t *testing.T, c *client.Client, name string, args any) *mcp.CallToolResult {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := c.CallTool(t.Context(), req)
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func decodeStructured[T any](t *testing.T, res *mcp.CallToolResult) ToolResult[T] {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if res.IsError {
		t.Fatalf("unexpected protocol-level error content: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured: %v", err)
	}
	var out ToolResult[T]
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured: %v\nraw=%s", err, string(raw))
	}
	return out
}

func TestNewValidation(t *testing.T) {
	svc := baseService(t, app.Options{})
	if _, err := New("", "1.0.0", svc); err == nil {
		t.Fatal("expected empty name error")
	}
	if _, err := New("name", "", svc); err == nil {
		t.Fatal("expected empty version error")
	}
	if _, err := New("name", "1.0.0", nil); err == nil {
		t.Fatal("expected nil service error")
	}
}

func TestListToolsAnnotationsAndSchemas(t *testing.T) {
	svc := baseService(t, app.Options{
		Statuses: []app.ProviderStatus{{Provider: domain.ProviderCrossref, Enabled: true}},
	})
	c := startInProcess(t, svc)

	listed, err := c.ListTools(t.Context(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if listed == nil || len(listed.Tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(listed.Tools))
	}

	wantNames := []string{
		"download_pdf",
		"find_fulltext",
		"get_paper",
		"list_venues",
		"search_papers",
		"service_status",
	}
	gotNames := make([]string, 0, len(listed.Tools))
	byName := map[string]mcp.Tool{}
	for _, tool := range listed.Tools {
		gotNames = append(gotNames, tool.Name)
		byName[tool.Name] = tool
	}
	sort.Strings(gotNames)
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("tool names = %v, want %v", gotNames, wantNames)
	}

	type annWant struct {
		title       string
		readOnly    bool
		destructive bool
		idempotent  bool
		openWorld   bool
	}
	wants := map[string]annWant{
		"search_papers":  {title: "Search Papers", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"get_paper":      {title: "Get Paper", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"list_venues":    {title: "List Venues", readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"find_fulltext":  {title: "Find Full Text", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"download_pdf":   {title: "Download PDF", readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"service_status": {title: "Service Status", readOnly: true, destructive: false, idempotent: true, openWorld: false},
	}

	for name, want := range wants {
		tool := byName[name]
		ann := tool.Annotations
		if ann.Title == "" {
			t.Fatalf("%s: empty title", name)
		}
		if ann.Title != want.title {
			t.Fatalf("%s title = %q, want %q", name, ann.Title, want.title)
		}
		if ann.ReadOnlyHint == nil || ann.DestructiveHint == nil || ann.IdempotentHint == nil || ann.OpenWorldHint == nil {
			t.Fatalf("%s: annotation pointers must all be non-nil: %+v", name, ann)
		}
		// Ensure no SDK defaults leaked (default Destructive=true, ReadOnly=false, Idempotent=false, OpenWorld=true).
		if *ann.ReadOnlyHint != want.readOnly {
			t.Fatalf("%s ReadOnlyHint = %v, want %v", name, *ann.ReadOnlyHint, want.readOnly)
		}
		if *ann.DestructiveHint != want.destructive {
			t.Fatalf("%s DestructiveHint = %v, want %v", name, *ann.DestructiveHint, want.destructive)
		}
		if *ann.IdempotentHint != want.idempotent {
			t.Fatalf("%s IdempotentHint = %v, want %v", name, *ann.IdempotentHint, want.idempotent)
		}
		if *ann.OpenWorldHint != want.openWorld {
			t.Fatalf("%s OpenWorldHint = %v, want %v", name, *ann.OpenWorldHint, want.openWorld)
		}
		if *ann.DestructiveHint {
			t.Fatalf("%s: DestructiveHint must be false", name)
		}
		if tool.RawInputSchema == nil && (tool.InputSchema.Type == "" && len(tool.InputSchema.Properties) == 0) {
			t.Fatalf("%s: missing input schema", name)
		}
		if tool.OutputSchema.Type == "" && len(tool.OutputSchema.Properties) == 0 {
			// Output schema may be object with properties; type should be object after WithOutputSchema.
			t.Fatalf("%s: missing output schema", name)
		}
	}

	// Explicitly check the two open-world=false tools and download ReadOnly=false.
	if *byName["list_venues"].Annotations.OpenWorldHint {
		t.Fatal("list_venues OpenWorldHint must be false")
	}
	if *byName["service_status"].Annotations.OpenWorldHint {
		t.Fatal("service_status OpenWorldHint must be false")
	}
	if *byName["download_pdf"].Annotations.ReadOnlyHint {
		t.Fatal("download_pdf ReadOnlyHint must be false")
	}
}

func TestSearchPapersSuccessAndPartialFailures(t *testing.T) {
	ok := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "OK", DOI: "10.1000/ok", Year: 2024}}}, nil
	}}
	fail := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{}, apperr.New(apperr.CodeRateLimited, "secret=token-xyz&api_key=abc")
	}}
	svc := baseService(t, app.Options{Searchers: []provider.Searcher{ok, fail}})
	c := startInProcess(t, svc)

	res := callTool(t, c, "search_papers", map[string]any{
		"query":   "laser",
		"sources": []any{string(domain.ProviderCrossref), string(domain.ProviderOpenAlex)},
	})
	out := decodeStructured[app.SearchOutput](t, res)
	if out.Error != nil {
		t.Fatalf("unexpected tool error: %+v", out.Error)
	}
	if out.Data == nil || len(out.Data.Works) == 0 {
		t.Fatalf("expected works, got %+v", out.Data)
	}
	if len(out.Data.Failures) == 0 {
		t.Fatal("expected partial failures")
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "token-xyz") || strings.Contains(string(raw), "api_key=abc") {
		t.Fatalf("secret-bearing provider error leaked: %s", string(raw))
	}
	for _, f := range out.Data.Failures {
		if f.Message == "" || strings.Contains(f.Message, "token") {
			t.Fatalf("unsanitized failure message: %+v", f)
		}
	}
}

func TestGetPaperInvalidAndSuccess(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderCrossref, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{Title: "Paper", DOI: doi, ID: "doi:" + doi}, nil
	}}
	svc := baseService(t, app.Options{DOIResolvers: []provider.Detailer{detailer}})
	c := startInProcess(t, svc)

	invalid := decodeStructured[domain.Work](t, callTool(t, c, "get_paper", map[string]any{}))
	if invalid.Error == nil || invalid.Error.Code != apperr.CodeInvalidArgument {
		t.Fatalf("expected invalid_argument, got %+v", invalid.Error)
	}
	if invalid.Data != nil {
		t.Fatalf("expected no data on error: %+v", invalid.Data)
	}
	if invalid.Error.Message == "" {
		t.Fatal("expected generic error message")
	}

	ok := decodeStructured[domain.Work](t, callTool(t, c, "get_paper", map[string]any{
		"doi": "10.1000/test",
	}))
	if ok.Error != nil {
		t.Fatalf("unexpected error: %+v", ok.Error)
	}
	if ok.Data == nil || ok.Data.DOI == "" {
		t.Fatalf("expected work data: %+v", ok.Data)
	}
}

func TestListVenuesAndServiceStatus(t *testing.T) {
	svc := baseService(t, app.Options{
		Statuses: []app.ProviderStatus{
			{Provider: domain.ProviderCrossref, Enabled: true, Message: "ok"},
			{Provider: domain.ProviderOpenAlex, Enabled: false, MissingCredentials: []string{"mailto"}},
		},
	})
	c := startInProcess(t, svc)

	venues := decodeStructured[ListVenuesOutput](t, callTool(t, c, "list_venues", map[string]any{}))
	if venues.Error != nil {
		t.Fatalf("list_venues error: %+v", venues.Error)
	}
	if venues.Data == nil || len(venues.Data.Venues) == 0 {
		t.Fatalf("expected venues: %+v", venues.Data)
	}

	status := decodeStructured[ServiceStatusOutput](t, callTool(t, c, "service_status", map[string]any{}))
	if status.Error != nil {
		t.Fatalf("service_status error: %+v", status.Error)
	}
	if status.Data == nil || len(status.Data.Providers) != 2 {
		t.Fatalf("expected 2 providers: %+v", status.Data)
	}
}

func TestFindFullTextRequiresExactlyOneOfWorkOrDOI(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderCrossref, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{
			Title: "Paper",
			DOI:   doi,
			FullTextCandidates: []domain.FullTextCandidate{{
				Provider: domain.ProviderUnpaywall,
				URL:      "https://example.com/a.pdf",
				Version:  domain.VersionPublished,
				Auth:     domain.AuthNone,
			}},
		}, nil
	}}
	finder := &fakeFinder{name: domain.ProviderUnpaywall, fn: func(_ context.Context, _ string) ([]domain.FullTextCandidate, error) {
		return []domain.FullTextCandidate{{
			Provider: domain.ProviderUnpaywall,
			URL:      "https://example.com/b.pdf",
			Version:  domain.VersionPublished,
			Auth:     domain.AuthNone,
			Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
		}}, nil
	}}
	svc := baseService(t, app.Options{
		DOIResolvers:    []provider.Detailer{detailer},
		FullTextFinders: []provider.FullTextFinder{finder},
	})
	c := startInProcess(t, svc)

	both := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{
		"doi":  "10.1000/x",
		"work": map[string]any{"title": "x", "doi": "10.1000/x"},
	}))
	if both.Error == nil || both.Error.Code != apperr.CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for both work+doi: %+v", both.Error)
	}

	none := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{}))
	if none.Error == nil || none.Error.Code != apperr.CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty input: %+v", none.Error)
	}

	byDOI := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{
		"doi": "10.1000/x",
	}))
	if byDOI.Error != nil {
		t.Fatalf("doi path error: %+v", byDOI.Error)
	}
	if byDOI.Data == nil || len(byDOI.Data.Candidates) == 0 {
		t.Fatalf("expected candidates: %+v", byDOI.Data)
	}

	byWork := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{
		"work": map[string]any{
			"title": "direct",
			"doi":   "10.1000/y",
			"fulltext_candidates": []any{
				map[string]any{
					"provider":   string(domain.ProviderArXiv),
					"url":        "https://arxiv.org/pdf/1234.5678",
					"version":    string(domain.VersionPreprint),
					"auth":       string(domain.AuthNone),
					"confidence": 0.9,
					"rights":     map[string]any{"access": string(domain.AccessOpenLicense)},
				},
			},
		},
	}))
	if byWork.Error != nil {
		t.Fatalf("work path error: %+v", byWork.Error)
	}
	if byWork.Data == nil || len(byWork.Data.Candidates) == 0 {
		t.Fatalf("expected server finder candidates: %+v", byWork.Data)
	}
	for _, candidate := range byWork.Data.Candidates {
		if strings.Contains(candidate.URL, "arxiv.org/pdf/1234.5678") {
			t.Fatalf("client-forged candidate was trusted: %+v", candidate)
		}
	}
}

func TestDownloadPDFResult(t *testing.T) {
	dl := &fakeDownloader{fn: func(_ context.Context, workID string, c domain.FullTextCandidate, filename string, _ access.Credentials) (domain.DownloadRecord, error) {
		if workID != "doi:10.1000/z" {
			return domain.DownloadRecord{}, errors.New("unexpected work id")
		}
		return domain.DownloadRecord{
			ID:           "dl-42",
			WorkID:       workID,
			CandidateURL: c.URL,
			Status:       domain.DownloadCompleted,
			FinalPath:    "papers/" + filename,
			SHA256:       "abc",
			UpdatedAt:    time.Unix(2, 0).UTC(),
		}, nil
	}}
	issuedCandidate := domain.FullTextCandidate{
		Provider: domain.ProviderUnpaywall,
		URL:      "https://example.com/secret-token=abc.pdf",
		Version:  domain.VersionPublished,
		Auth:     domain.AuthNone,
		Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
	}
	finder := &fakeFinder{name: domain.ProviderUnpaywall, fn: func(context.Context, string) ([]domain.FullTextCandidate, error) {
		return []domain.FullTextCandidate{issuedCandidate}, nil
	}}
	svc := baseService(t, app.Options{Downloader: dl, FullTextFinders: []provider.FullTextFinder{finder}})
	c := startInProcess(t, svc)
	issued := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{
		"work": map[string]any{"id": "doi:10.1000/z", "doi": "10.1000/z"},
	}))
	if issued.Error != nil || issued.Data == nil || len(issued.Data.Candidates) != 1 {
		t.Fatalf("candidate issue failed: %+v", issued)
	}

	out := decodeStructured[domain.DownloadRecord](t, callTool(t, c, "download_pdf", map[string]any{
		"work_id": "doi:10.1000/z",
		"candidate": map[string]any{
			"provider":   string(issuedCandidate.Provider),
			"url":        issuedCandidate.URL,
			"version":    string(issuedCandidate.Version),
			"auth":       string(issuedCandidate.Auth),
			"confidence": issuedCandidate.Confidence,
			"rights":     map[string]any{"access": string(issuedCandidate.Rights.Access)},
		},
		"filename": "paper.pdf",
	}))
	if out.Error != nil {
		t.Fatalf("download error: %+v", out.Error)
	}
	if out.Data == nil || out.Data.ID != "dl-42" || out.Data.Status != domain.DownloadCompleted {
		t.Fatalf("unexpected download record: %+v", out.Data)
	}
	if out.Data.FinalPath != "papers/paper.pdf" {
		t.Fatalf("final path = %q", out.Data.FinalPath)
	}
}

func TestToolErrorsDoNotLeakProviderSecrets(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderCrossref, fn: func(_ context.Context, _ string) (domain.Work, error) {
		return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "upstream secret=super-secret-key")
	}}
	svc := baseService(t, app.Options{DOIResolvers: []provider.Detailer{detailer}})
	c := startInProcess(t, svc)

	out := decodeStructured[domain.Work](t, callTool(t, c, "get_paper", map[string]any{
		"doi": "10.1000/fail",
	}))
	if out.Error == nil {
		t.Fatal("expected tool error")
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "super-secret-key") {
		t.Fatalf("secret leaked in tool result: %s", string(raw))
	}
	if out.Error.Code != apperr.CodeProviderUnavailable {
		t.Fatalf("code = %s", out.Error.Code)
	}
	if out.Error.Message != msgGetPaperFailed {
		t.Fatalf("message = %q, want generic %q", out.Error.Message, msgGetPaperFailed)
	}
}
