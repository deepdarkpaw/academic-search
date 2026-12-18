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
	if listed == nil || len(listed.Tools) != 10 {
		t.Fatalf("expected 10 tools, got %d", len(listed.Tools))
	}

	wantNames := []string{
		"download_pdf",
		"find_fulltext",
		"get_paper",
		"list_venues",
		"research_continue",
		"research_results",
		"research_start",
		"research_status",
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
		"search_papers":     {title: "Search Papers", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"get_paper":         {title: "Get Paper", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"list_venues":       {title: "List Venues", readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"find_fulltext":     {title: "Find Full Text", readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"download_pdf":      {title: "Download PDF", readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"service_status":    {title: "Service Status", readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"research_start":    {title: "Start Research", readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"research_continue": {title: "Continue Research", readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"research_status":   {title: "Research Status", readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"research_results":  {title: "Research Results", readOnly: true, destructive: false, idempotent: true, openWorld: false},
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
	out := decodeStructured[SearchPapersOutput](t, res)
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

	invalid := decodeStructured[Paper](t, callTool(t, c, "get_paper", map[string]any{}))
	if invalid.Error == nil || invalid.Error.Code != apperr.CodeInvalidArgument {
		t.Fatalf("expected invalid_argument, got %+v", invalid.Error)
	}
	if invalid.Data != nil {
		t.Fatalf("expected no data on error: %+v", invalid.Data)
	}
	if invalid.Error.Message == "" {
		t.Fatal("expected generic error message")
	}

	ok := decodeStructured[Paper](t, callTool(t, c, "get_paper", map[string]any{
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

	for _, query := range []string{"quantum elec", "00189197"} {
		matches := decodeStructured[ListVenuesOutput](t, callTool(t, c, "list_venues", map[string]any{"query": query}))
		if matches.Data == nil || len(matches.Data.Venues) != 1 || matches.Data.Venues[0].ID != "ieee-jqe" {
			t.Fatalf("list_venues(%q): %+v", query, matches)
		}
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
			"doi": "10.1000/y",
		},
	}))
	if byWork.Error != nil {
		t.Fatalf("work path error: %+v", byWork.Error)
	}
	if byWork.Data == nil || len(byWork.Data.Candidates) == 0 {
		t.Fatalf("expected server finder candidates: %+v", byWork.Data)
	}
}

func TestColdWorkRefAndDownloadByIssuedID(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderOpenAlex, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{DOI: doi, FullTextCandidates: []domain.FullTextCandidate{{
			Provider: domain.ProviderOpenAlex, URL: "https://repo.test/a.pdf", Auth: domain.AuthNone,
			Rights: domain.RightsStatus{Access: domain.AccessFreeToRead}, Version: domain.VersionAccepted,
		}}}, nil
	}}
	c := startInProcess(t, baseService(t, app.Options{DOIResolvers: []provider.Detailer{detailer}}))
	for _, ref := range []map[string]any{{"doi": "10.1000/a"}, {"id": "doi:10.1000/b"}} {
		found := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{"work": ref}))
		if found.Error != nil || found.Data == nil || len(found.Data.Candidates) != 1 || found.Data.WorkID == "" {
			t.Fatalf("cold lookup: %+v", found)
		}
		dl := decodeStructured[domain.DownloadRecord](t, callTool(t, c, "download_pdf", map[string]any{"work_id": found.Data.WorkID}))
		if dl.Error != nil || dl.Data == nil || dl.Data.CandidateURL != found.Data.Candidates[0].URL {
			t.Fatalf("issued download: %+v", dl)
		}
	}
	missing := decodeStructured[domain.DownloadRecord](t, callTool(t, c, "download_pdf", map[string]any{"work_id": "10.1000/never-issued"}))
	if missing.Error == nil || missing.Error.Code != apperr.CodeNotFound {
		t.Fatalf("unissued work: %+v", missing)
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

	out := decodeStructured[Paper](t, callTool(t, c, "get_paper", map[string]any{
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

func TestCompactPaperOutputAndAuthorNames(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderCrossref, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{
			ID:    "doi:" + doi,
			DOI:   doi,
			Title: "Compact Paper",
			Authors: []domain.Author{
				{Name: "  Alice Full  "},
				{Given: "Bob", Family: "Builder"},
				{Given: "", Family: "", Name: "", ORCID: "0000-0001-2345-6789"},
			},
			Abstract:      "summary",
			Year:          2024,
			VenueID:       "optics-letters",
			CitationCount: 3,
			ExternalIDs: map[domain.Provider]string{
				domain.ProviderCrossref: doi,
				domain.ProviderOpenAlex: "W123",
			},
			ProviderRecords: []domain.ProviderRecord{
				{Provider: domain.ProviderCrossref, OriginalID: "cr-1", SourceURL: "https://example.com/cr"},
				{Provider: domain.ProviderOpenAlex, OriginalID: "oa-1"},
				{Provider: domain.ProviderCrossref, OriginalID: "cr-dup"},
			},
			Provenance: map[string][]domain.FieldSource{
				"title": {{Provider: domain.ProviderCrossref, RecordID: "cr-1"}},
			},
			FullTextCandidates: []domain.FullTextCandidate{{
				Provider: domain.ProviderUnpaywall,
				URL:      "https://example.com/paper.pdf",
				Version:  domain.VersionPublished,
				Auth:     domain.AuthNone,
			}},
		}, nil
	}}
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{
			ID:    "doi:10.1000/search",
			DOI:   "10.1000/search",
			Title: "Search Hit",
			Authors: []domain.Author{
				{Given: "Carol", Family: "Author"},
			},
			ProviderRecords: []domain.ProviderRecord{
				{Provider: domain.ProviderCrossref, OriginalID: "cr-s"},
			},
			Provenance: map[string][]domain.FieldSource{
				"title": {{Provider: domain.ProviderCrossref}},
			},
		}}}, nil
	}}
	svc := baseService(t, app.Options{
		Searchers:    []provider.Searcher{searcher},
		DOIResolvers: []provider.Detailer{detailer},
	})
	c := startInProcess(t, svc)

	search := decodeStructured[SearchPapersOutput](t, callTool(t, c, "search_papers", map[string]any{
		"query": "compact",
	}))
	if search.Error != nil || search.Data == nil || len(search.Data.Works) != 1 {
		t.Fatalf("search output: %+v", search)
	}
	assertCompactPaperJSON(t, search)
	if got := search.Data.Works[0].Authors; len(got) != 1 || got[0] != "Carol Author" {
		t.Fatalf("search authors = %#v", got)
	}
	if search.Data.Works[0].ID != "" {
		t.Fatalf("search work id should be omitted when DOI present: %#v", search.Data.Works[0])
	}
	if search.Data.Works[0].DOI != "10.1000/search" {
		t.Fatalf("search doi = %q", search.Data.Works[0].DOI)
	}

	paper := decodeStructured[Paper](t, callTool(t, c, "get_paper", map[string]any{
		"doi": "10.1000/compact",
	}))
	if paper.Error != nil || paper.Data == nil {
		t.Fatalf("get_paper: %+v", paper)
	}
	assertCompactPaperJSON(t, paper)
	if paper.Data.ID != "" {
		t.Fatalf("get_paper id should be omitted when DOI present: %#v", paper.Data)
	}
	if paper.Data.DOI != "10.1000/compact" {
		t.Fatalf("doi = %q", paper.Data.DOI)
	}
	if want := []string{"Alice Full", "Bob Builder"}; !stringSliceEqual(paper.Data.Authors, want) {
		t.Fatalf("authors = %#v, want %#v", paper.Data.Authors, want)
	}
	if _, ok := paper.Data.ExternalIDs[domain.ProviderCrossref]; ok {
		t.Fatalf("external_ids should drop DOI-only values: %#v", paper.Data.ExternalIDs)
	}
	if paper.Data.ExternalIDs[domain.ProviderOpenAlex] != "W123" {
		t.Fatalf("external_ids = %#v", paper.Data.ExternalIDs)
	}
	if want := []domain.Provider{domain.ProviderCrossref, domain.ProviderOpenAlex}; !providerSliceEqual(paper.Data.Sources, want) {
		t.Fatalf("sources = %#v, want %#v", paper.Data.Sources, want)
	}
	if len(paper.Data.FullTextCandidates) != 1 {
		t.Fatalf("fulltext candidates = %#v", paper.Data.FullTextCandidates)
	}
}

func TestCompactPaperRetainsIDWithoutDOI(t *testing.T) {
	detailer := &fakeDetailer{name: domain.ProviderCrossref, fn: func(context.Context, string) (domain.Work, error) {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "unused")
	}}
	openalex := &fakeOpenAlexDetail{fn: func(_ context.Context, id string) (domain.Work, error) {
		return domain.Work{
			ID:    "openalex:" + id,
			Title: "No DOI Paper",
			Authors: []domain.Author{
				{Given: "Dana", Family: "NoDOI"},
			},
			ExternalIDs: map[domain.Provider]string{
				domain.ProviderOpenAlex: id,
			},
			ProviderRecords: []domain.ProviderRecord{
				{Provider: domain.ProviderOpenAlex, OriginalID: id, SourceURL: "https://openalex.org/" + id},
			},
			Provenance: map[string][]domain.FieldSource{
				"title": {{Provider: domain.ProviderOpenAlex, RecordID: id, SourceURL: "https://openalex.org/" + id}},
			},
		}, nil
	}}
	svc := baseService(t, app.Options{
		DOIResolvers: []provider.Detailer{detailer},
		OpenAlex:     openalex,
	})
	c := startInProcess(t, svc)

	out := decodeStructured[Paper](t, callTool(t, c, "get_paper", map[string]any{
		"openalex_id": "W999",
	}))
	if out.Error != nil || out.Data == nil {
		t.Fatalf("get_paper: %+v", out)
	}
	assertCompactPaperJSON(t, out)
	if out.Data.DOI != "" {
		t.Fatalf("expected empty DOI, got %q", out.Data.DOI)
	}
	if out.Data.ID != "openalex:W999" {
		t.Fatalf("id = %q", out.Data.ID)
	}
	if len(out.Data.ExternalIDs) != 0 {
		t.Fatalf("external_ids duplicated public id: %#v", out.Data.ExternalIDs)
	}
	if !stringSliceEqual(out.Data.Authors, []string{"Dana NoDOI"}) {
		t.Fatalf("authors = %#v", out.Data.Authors)
	}
}

func TestFindFullTextRejectsEmptyOrInvalidPaperRef(t *testing.T) {
	svc := baseService(t, app.Options{})
	c := startInProcess(t, svc)
	for name, work := range map[string]any{
		"empty":       map[string]any{},
		"invalid_doi": map[string]any{"doi": "not-a-doi"},
	} {
		t.Run(name, func(t *testing.T) {
			out := decodeStructured[app.FullTextOutput](t, callTool(t, c, "find_fulltext", map[string]any{"work": work}))
			if out.Error == nil || out.Error.Code != apperr.CodeInvalidArgument {
				t.Fatalf("error=%+v", out.Error)
			}
		})
	}
}

func TestFindFullTextInputSchemaIsPaperRef(t *testing.T) {
	svc := baseService(t, app.Options{})
	c := startInProcess(t, svc)

	listed, err := c.ListTools(t.Context(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var tool mcp.Tool
	for _, item := range listed.Tools {
		if item.Name == "find_fulltext" {
			tool = item
			break
		}
	}
	if tool.Name == "" {
		t.Fatal("find_fulltext tool missing")
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal input schema: %v", err)
	}
	if tool.RawInputSchema != nil {
		raw = tool.RawInputSchema
	}
	body := string(raw)
	for _, forbidden := range []string{
		"provider_records",
		"provenance",
		"fulltext_candidates",
		"citation_count",
		"venue_id",
		"abstract",
		"authors",
		"title",
		"original_id",
		"source_url",
		"orcid",
		"given",
		"family",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("find_fulltext input schema still exposes %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "\"id\"") || !strings.Contains(body, "\"doi\"") {
		t.Fatalf("find_fulltext input schema missing id/doi: %s", body)
	}
}

func TestDownloadPDFAcceptsRawDOIWorkID(t *testing.T) {
	dl := &fakeDownloader{fn: func(_ context.Context, workID string, c domain.FullTextCandidate, filename string, _ access.Credentials) (domain.DownloadRecord, error) {
		if workID != "doi:10.1000/raw" {
			return domain.DownloadRecord{}, errors.New("unexpected work id: " + workID)
		}
		return domain.DownloadRecord{
			ID:           "dl-raw",
			WorkID:       workID,
			CandidateURL: c.URL,
			Status:       domain.DownloadCompleted,
			FinalPath:    "papers/" + filename,
			UpdatedAt:    time.Unix(3, 0).UTC(),
		}, nil
	}}
	issuedCandidate := domain.FullTextCandidate{
		Provider: domain.ProviderUnpaywall,
		URL:      "https://example.com/raw.pdf",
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
		"work": map[string]any{"id": "doi:10.1000/raw", "doi": "10.1000/raw"},
	}))
	if issued.Error != nil || issued.Data == nil || len(issued.Data.Candidates) != 1 {
		t.Fatalf("candidate issue failed: %+v", issued)
	}

	out := decodeStructured[domain.DownloadRecord](t, callTool(t, c, "download_pdf", map[string]any{
		"work_id": "https://doi.org/10.1000/raw",
		"candidate": map[string]any{
			"provider":   string(issuedCandidate.Provider),
			"url":        issuedCandidate.URL,
			"version":    string(issuedCandidate.Version),
			"auth":       string(issuedCandidate.Auth),
			"confidence": issuedCandidate.Confidence,
			"rights":     map[string]any{"access": string(issuedCandidate.Rights.Access)},
		},
		"filename": "raw.pdf",
	}))
	if out.Error != nil {
		t.Fatalf("download error: %+v", out.Error)
	}
	if out.Data == nil || out.Data.ID != "dl-raw" || out.Data.WorkID != "doi:10.1000/raw" {
		t.Fatalf("unexpected download record: %+v", out.Data)
	}
}

func TestPaperCreditsJStageOnlyWhenPresent(t *testing.T) {
	work := domain.Work{ProviderRecords: []domain.ProviderRecord{{Provider: domain.ProviderCrossref}}}
	if PaperFromWork(work).SourceCredit != "" {
		t.Fatal("unexpected J-STAGE attribution")
	}
	work.ProviderRecords = append(work.ProviderRecords, domain.ProviderRecord{Provider: domain.ProviderJStage})
	if !strings.Contains(PaperFromWork(work).SourceCredit, "https://www.jstage.jst.go.jp/") {
		t.Fatal("missing credit for merged J-STAGE record")
	}
}

// fakeOpenAlexDetail satisfies app.WorkIDGetter for get_paper tests.
type fakeOpenAlexDetail struct {
	fn func(context.Context, string) (domain.Work, error)
}

func (f *fakeOpenAlexDetail) GetByID(ctx context.Context, id string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, id)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

func assertCompactPaperJSON(t *testing.T, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{
		"provider_records",
		"provenance",
		"original_id",
		"source_url",
		"\"given\"",
		"\"family\"",
		"\"orcid\"",
		"field_source",
		"record_id",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("forbidden key %q present in compact output: %s", forbidden, body)
		}
	}
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func providerSliceEqual(a, b []domain.Provider) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
