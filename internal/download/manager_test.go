package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// ---- fakes ----

type memRepo struct {
	mu   sync.Mutex
	data map[string]domain.DownloadRecord
}

func newMemRepo() *memRepo {
	return &memRepo{data: map[string]domain.DownloadRecord{}}
}

func (r *memRepo) SaveDownload(_ context.Context, rec domain.DownloadRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := rec
	r.data[rec.ID] = cp
	return nil
}

func (r *memRepo) GetDownload(_ context.Context, id string) (domain.DownloadRecord, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.data[id]
	return rec, ok, nil
}

func (r *memRepo) ListIncompleteDownloads(_ context.Context) ([]domain.DownloadRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.DownloadRecord, 0, len(r.data))
	for _, rec := range r.data {
		if rec.Status != domain.DownloadCompleted {
			out = append(out, rec)
		}
	}
	return out, nil
}

type okValidator struct{}

func (okValidator) Validate(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte("%PDF-")) {
		return apperr.New(apperr.CodeCorrupted, "missing magic")
	}
	if !bytes.Contains(data, []byte("%%EOF")) {
		return apperr.New(apperr.CodeCorrupted, "missing eof")
	}
	return nil
}

type failValidator struct{ err error }

func (v failValidator) Validate(string) error { return v.err }

func testManager(t *testing.T, client *http.Client, repo Repository, validator Validator, maxBytes int64) *Manager {
	t.Helper()
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	if validator == nil {
		validator = okValidator{}
	}
	if repo == nil {
		repo = newMemRepo()
	}
	root := t.TempDir()
	m, err := New(Config{
		Root:                 root,
		MaxBytes:             maxBytes,
		Concurrency:          2,
		MaxRetries:           4,
		UserAgent:            "academic-search-test",
		AllowPrivateNetworks: true,
	}, client, repo, validator)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func candidate(url string) domain.FullTextCandidate {
	return domain.FullTextCandidate{
		Provider: domain.ProviderArXiv,
		URL:      url,
		Version:  domain.VersionPublished,
		Rights: domain.RightsStatus{
			Access: domain.AccessOpenLicense,
		},
		Auth:       domain.AuthNone,
		Confidence: 1,
		MIMEType:   "application/pdf",
	}
}

func openCreds() access.Credentials {
	return access.Credentials{}
}

// ---- tests ----

func TestDownload200Success(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", `"abc123"`)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)))
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	m := testManager(t, srv.Client(), nil, nil, 0)
	rec, err := m.Download(context.Background(), "work-1", candidate(srv.URL+"/a.pdf"), "paper.pdf", openCreds())
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if rec.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", rec.Status)
	}
	if !fileExists(rec.FinalPath) {
		t.Fatalf("final missing: %s", rec.FinalPath)
	}
	got, _ := os.ReadFile(rec.FinalPath)
	if !bytes.Equal(got, pdf) {
		t.Fatalf("content mismatch len got=%d want=%d", len(got), len(pdf))
	}
	if rec.ETag != `"abc123"` {
		t.Fatalf("etag=%q", rec.ETag)
	}
	sum := sha256.Sum256(pdf)
	if rec.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha mismatch")
	}
}

func TestSkipValidCompleted(t *testing.T) {
	pdf := fixturePDF()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	rec1, err := m.Download(context.Background(), "work-1", candidate(srv.URL), "skip.pdf", openCreds())
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	rec2, err := m.Download(context.Background(), "work-1", candidate(srv.URL), "skip.pdf", openCreds())
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 network hit, got %d", hits.Load())
	}
	if rec2.ID != rec1.ID || rec2.Status != domain.DownloadCompleted {
		t.Fatalf("unexpected second record: %+v", rec2)
	}
}

func TestResume206(t *testing.T) {
	pdf := fixturePDF()
	const etag = `"resume-etag"`
	var sawRange atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng == "" {
			// first full request not expected in this test setup; serve full
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("ETag", etag)
			_, _ = w.Write(pdf)
			return
		}
		sawRange.Store(true)
		if r.Header.Get("If-Range") != etag {
			t.Errorf("If-Range=%q", r.Header.Get("If-Range"))
		}
		// parse bytes=N-
		var start int
		_, _ = fmt.Sscanf(rng, "bytes=%d-", &start)
		part := pdf[start:]
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(pdf)-1, len(pdf)))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "resume.pdf")
	temp := final + ".tmp"
	id := recordID("work-r", srv.URL, final)

	// Seed partial temp + record.
	half := len(pdf) / 2
	if err := os.WriteFile(temp, pdf[:half], 0o600); err != nil {
		t.Fatal(err)
	}
	rec := domain.DownloadRecord{
		ID:            id,
		WorkID:        "work-r",
		CandidateURL:  srv.URL,
		Status:        domain.DownloadFailed,
		TemporaryPath: temp,
		FinalPath:     final,
		Offset:        int64(half),
		ETag:          etag,
		Length:        int64(len(pdf)),
		ErrorCode:     string(apperr.CodeProviderUnavailable),
		UpdatedAt:     time.Now().UTC(),
	}
	if err := repo.SaveDownload(context.Background(), rec); err != nil {
		t.Fatal(err)
	}

	out, err := m.Download(context.Background(), "work-r", candidate(srv.URL), "resume.pdf", openCreds())
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !sawRange.Load() {
		t.Fatal("expected Range request")
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", out.Status)
	}
	got, _ := os.ReadFile(out.FinalPath)
	if !bytes.Equal(got, pdf) {
		t.Fatalf("resumed content mismatch")
	}
}

func TestIgnoredRange200Restart(t *testing.T) {
	pdf := fixturePDF()
	const etag = `"full-etag"`
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// Always ignore Range and return 200 full body.
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)))
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "restart.pdf")
	temp := final + ".tmp"
	id := recordID("work-x", srv.URL, final)
	junk := append([]byte("%PDF-1.4\njunk"), pdf[:10]...)
	if err := os.WriteFile(temp, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: id, WorkID: "work-x", CandidateURL: srv.URL, Status: domain.DownloadFailed,
		TemporaryPath: temp, FinalPath: final, Offset: int64(len(junk)), ETag: etag,
	})

	out, err := m.Download(context.Background(), "work-x", candidate(srv.URL), "restart.pdf", openCreds())
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	got, _ := os.ReadFile(out.FinalPath)
	if !bytes.Equal(got, pdf) {
		t.Fatalf("expected full restart content")
	}
}

func TestETagChangeRestart(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			// Simulate changed object: 200 full with new etag (If-Range mismatch style),
			// or 206 with different etag.
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("ETag", `"new-etag"`)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 10-%d/%d", len(pdf)-1, len(pdf)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)-10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(pdf[10:])
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", `"new-etag"`)
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "etag.pdf")
	temp := final + ".tmp"
	id := recordID("work-e", srv.URL, final)
	if err := os.WriteFile(temp, pdf[:10], 0o600); err != nil {
		t.Fatal(err)
	}
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: id, WorkID: "work-e", CandidateURL: srv.URL, Status: domain.DownloadFailed,
		TemporaryPath: temp, FinalPath: final, Offset: 10, ETag: `"old-etag"`,
	})

	// First attempt may fail with changed_remote then retry full; with MaxRetries should succeed.
	out, err := m.Download(context.Background(), "work-e", candidate(srv.URL), "etag.pdf", openCreds())
	if err != nil {
		t.Fatalf("download after etag change: %v", err)
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s code=%s", out.Status, out.ErrorCode)
	}
	got, _ := os.ReadFile(out.FinalPath)
	if !bytes.Equal(got, pdf) {
		t.Fatalf("content after etag restart mismatch")
	}
}

func TestBadContentRange(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("ETag", `"e"`)
			w.Header().Set("Content-Range", "bytes 0-10/"+fmt.Sprint(len(pdf))) // wrong start for offset>0
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(pdf[:11])
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", `"e"`)
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "badcr.pdf")
	temp := final + ".tmp"
	id := recordID("work-b", srv.URL, final)
	_ = os.WriteFile(temp, pdf[:20], 0o600)
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: id, WorkID: "work-b", CandidateURL: srv.URL, Status: domain.DownloadFailed,
		TemporaryPath: temp, FinalPath: final, Offset: 20, ETag: `"e"`,
	})

	// Should recover via retry/restart path and complete, or fail changed_remote permanently after retries.
	_, err := m.Download(context.Background(), "work-b", candidate(srv.URL), "badcr.pdf", openCreds())
	// Either success after restart on subsequent attempt without range, or stable changed_remote.
	if err != nil && apperr.CodeOf(err) != apperr.CodeChangedRemote {
		// On bad content-range we truncate and return changed_remote; retries may then full-get.
		// Accept success or changed_remote only.
		t.Fatalf("unexpected err: %v code=%s", err, apperr.CodeOf(err))
	}
}

func Test416Complete(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(pdf)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "done416.pdf")
	temp := final + ".tmp"
	id := recordID("work-416", srv.URL, final)
	if err := os.WriteFile(temp, pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: id, WorkID: "work-416", CandidateURL: srv.URL, Status: domain.DownloadFailed,
		TemporaryPath: temp, FinalPath: final, Offset: int64(len(pdf)), ETag: `"e"`, Length: int64(len(pdf)),
	})

	out, err := m.Download(context.Background(), "work-416", candidate(srv.URL), "done416.pdf", openCreds())
	if err != nil {
		t.Fatalf("416 complete: %v", err)
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", out.Status)
	}
}

func Test416Restart(t *testing.T) {
	pdf := fixturePDF()
	var stage atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stage.Load() == 0 && r.Header.Get("Range") != "" {
			stage.Add(1)
			w.Header().Set("Content-Range", "bytes */9999")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", `"n"`)
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	final := filepath.Join(m.root, "r416.pdf")
	temp := final + ".tmp"
	id := recordID("work-416r", srv.URL, final)
	_ = os.WriteFile(temp, pdf[:5], 0o600)
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: id, WorkID: "work-416r", CandidateURL: srv.URL, Status: domain.DownloadFailed,
		TemporaryPath: temp, FinalPath: final, Offset: 5, ETag: `"old"`,
	})

	out, err := m.Download(context.Background(), "work-416r", candidate(srv.URL), "r416.pdf", openCreds())
	if err != nil {
		t.Fatalf("416 restart: %v", err)
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", out.Status)
	}
}

func TestInterruptedBodyThenResume(t *testing.T) {
	pdf := fixturePDF()
	const etag = `"int-etag"`
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)))
			// Partial write then close.
			hj, ok := w.(http.Flusher)
			_, _ = w.Write(pdf[:len(pdf)/3])
			if ok {
				hj.Flush()
			}
			// Force connection close mid-body by hijacking if possible.
			if h, ok := w.(http.Hijacker); ok {
				conn, _, err := h.Hijack()
				if err == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		// Resume path
		rng := r.Header.Get("Range")
		var start int
		if rng != "" {
			_, _ = fmt.Sscanf(rng, "bytes=%d-", &start)
		}
		if start < 0 || start > len(pdf) {
			start = 0
		}
		part := pdf[start:]
		if start > 0 {
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(pdf)-1, len(pdf)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(part)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(part)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", etag)
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	m := testManager(t, srv.Client(), nil, nil, 0)
	out, err := m.Download(context.Background(), "work-int", candidate(srv.URL), "int.pdf", openCreds())
	if err != nil {
		t.Fatalf("interrupted resume: %v", err)
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", out.Status)
	}
	got, _ := os.ReadFile(out.FinalPath)
	if !bytes.Equal(got, pdf) {
		t.Fatalf("content mismatch after interrupt/resume")
	}
}

func Test429RetryAfter(t *testing.T) {
	pdf := fixturePDF()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	m := testManager(t, srv.Client(), nil, nil, 0)
	out, err := m.Download(context.Background(), "work-429", candidate(srv.URL), "r429.pdf", openCreds())
	if err != nil {
		t.Fatalf("429: %v", err)
	}
	if out.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", out.Status)
	}
	if calls.Load() < 2 {
		t.Fatalf("expected retry, calls=%d", calls.Load())
	}
}

func Test401NoRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("login required"))
	}))
	defer srv.Close()

	m := testManager(t, srv.Client(), nil, nil, 0)
	_, err := m.Download(context.Background(), "work-401", candidate(srv.URL), "a401.pdf", openCreds())
	if err == nil {
		t.Fatal("expected error")
	}
	if apperr.CodeOf(err) != apperr.CodeAuthRequired {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected no retry, calls=%d", calls.Load())
	}
}

func TestHTMLLoginChallenge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>Please log in with username and password</body></html>`))
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 0)
	_, err := m.Download(context.Background(), "work-html", candidate(srv.URL), "html.pdf", openCreds())
	if apperr.CodeOf(err) != apperr.CodeAuthRequired && apperr.CodeOf(err) != apperr.CodeNotPDF {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}

func TestCaptchaHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>captcha challenge required</body></html>`))
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 0)
	_, err := m.Download(context.Background(), "work-cap", candidate(srv.URL), "cap.pdf", openCreds())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}

func TestFakeCorruptPDF(t *testing.T) {
	// Magic looks like PDF but missing EOF / fails validator.
	body := []byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, okValidator{}, 0)
	_, err := m.Download(context.Background(), "work-bad", candidate(srv.URL), "bad.pdf", openCreds())
	if err == nil {
		t.Fatal("expected corruption error")
	}
	if apperr.CodeOf(err) != apperr.CodeCorrupted {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}

func TestMaxSize(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)))
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 100) // tiny max
	_, err := m.Download(context.Background(), "work-max", candidate(srv.URL), "max.pdf", openCreds())
	if err == nil {
		t.Fatal("expected max size error")
	}
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}

func TestDownloadTransferBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	m, err := New(Config{Root: t.TempDir(), Concurrency: 1, MaxBytes: 1 << 20, Timeout: 80 * time.Millisecond, AllowPrivateNetworks: true}, srv.Client(), newMemRepo(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	rec, err := m.Download(t.Context(), "stalled", candidate(srv.URL), "stalled.pdf", openCreds())
	if !errors.Is(err, context.DeadlineExceeded) || rec.Status != domain.DownloadFailed {
		t.Fatalf("transfer budget did not stop stalled transfer: %+v %v", rec, err)
	}
}

func TestContextCancelPersistence(t *testing.T) {
	pdf := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("x"), 8192)...)
	pdf = append(pdf, []byte("\n%%EOF\n")...)
	// Gate lets the client consume the first chunk and open the temp file before cancel.
	block := make(chan struct{})
	first := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", `"c"`)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pdf)))
		flusher, _ := w.(http.Flusher)
		// Write enough to pass peek (4KiB) and enter the stream loop.
		chunk := pdf[:5000]
		_, _ = w.Write(chunk)
		if flusher != nil {
			flusher.Flush()
		}
		close(first)
		<-block
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, nil, 0)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-first
		// Allow the client to write the first chunk to disk.
		time.Sleep(100 * time.Millisecond)
		cancel()
		close(block)
	}()
	rec, err := m.Download(ctx, "work-cancel", candidate(srv.URL), "cancel.pdf", openCreds())
	if err == nil {
		t.Fatal("expected cancel error")
	}
	if rec.Status != domain.DownloadFailed {
		t.Fatalf("status=%s", rec.Status)
	}
	if rec.ErrorCode != "interrupted" {
		t.Fatalf("error_code=%s", rec.ErrorCode)
	}
	if rec.TemporaryPath == "" || !fileExists(rec.TemporaryPath) {
		t.Fatalf("expected temp kept, path=%q exists=%v", rec.TemporaryPath, fileExists(rec.TemporaryPath))
	}
	if rec.Offset <= 0 {
		t.Fatalf("expected offset persisted, got %d", rec.Offset)
	}
}

func TestFilenameTraversalAndReserved(t *testing.T) {
	cases := []string{
		"../x.pdf",
		`..\x.pdf`,
		"/abs.pdf",
		"CON.pdf",
		"COM1.extra.pdf",
		"paper.pdf:stream",
		"bad?.pdf",
		"nul.pdf",
		"a/b.pdf",
		"foo\x00.pdf",
	}
	for _, c := range cases {
		if _, err := SafeFilename(c); err == nil {
			t.Fatalf("expected reject for %q", c)
		}
	}
	ok, err := SafeFilename("My Paper.PDF")
	if err != nil || ok != "My Paper.pdf" {
		t.Fatalf("got %q err=%v", ok, err)
	}
	ok, err = SafeFilename("plain")
	if err != nil || ok != "plain.pdf" {
		t.Fatalf("got %q err=%v", ok, err)
	}
}

func TestPrivateNetworkDeniedByDefault(t *testing.T) {
	m, err := New(Config{
		Root: t.TempDir(), MaxBytes: 1 << 20, Concurrency: 1, MaxRetries: 1,
	}, &http.Client{}, newMemRepo(), okValidator{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	_, err = m.Download(context.Background(), "private", candidate("http://127.0.0.1/file.pdf"), "private.pdf", openCreds())
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("code=%q err=%v", apperr.CodeOf(err), err)
	}
}

func TestNonPublicAddressClassification(t *testing.T) {
	for _, raw := range []string{
		"0.0.0.1", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254",
		"172.16.0.1", "192.168.0.1", "198.18.0.1", "203.0.113.1", "::1", "fc00::1", "fe80::1",
	} {
		if isPublicIP(net.ParseIP(raw)) {
			t.Fatalf("%s classified as public", raw)
		}
	}
	if !isPublicIP(net.ParseIP("1.1.1.1")) || !isPublicIP(net.ParseIP("2606:4700:4700::1111")) {
		t.Fatal("known public addresses were rejected")
	}
}

func TestCredentialedRedirectCannotChangeHost(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()

	client := secureHTTPClient(source.Client(), networkPolicy{allowPrivate: true})
	request, _ := http.NewRequest(http.MethodGet, source.URL, nil)
	request = request.WithContext(context.WithValue(request.Context(), authBoundHostKey{}, request.URL.Host))
	_, err := client.Do(request)
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("code=%q err=%v", apperr.CodeOf(err), err)
	}
}

func TestConflictSameAndDifferent(t *testing.T) {
	pdf := fixturePDF()
	other := append([]byte{}, pdf...)
	// Change a non-critical trailing comment area if possible; else append after EOF is invalid.
	// Build alternate valid-looking content with same magic/EOF for okValidator, different bytes.
	other = bytes.Replace(other, []byte("pdfcpu"), []byte("pdfcpx"), 1)
	if bytes.Equal(other, pdf) {
		other = append([]byte("%PDF-1.4\n% different\n"), pdf[len("%PDF-1.4\n"):]...)
	}

	var body []byte
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		b := body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(b)
	}))
	defer srv.Close()

	repo := newMemRepo()
	m := testManager(t, srv.Client(), repo, okValidator{}, 0)

	// First download.
	mu.Lock()
	body = pdf
	mu.Unlock()
	rec1, err := m.Download(context.Background(), "work-c1", candidate(srv.URL+"/1"), "conflict.pdf", openCreds())
	if err != nil {
		t.Fatalf("first: %v", err)
	}

	// Same content different work id -> same filename conflict with same SHA should reuse/delete temp.
	mu.Lock()
	body = pdf
	mu.Unlock()
	rec2, err := m.Download(context.Background(), "work-c2", candidate(srv.URL+"/2"), "conflict.pdf", openCreds())
	if err != nil {
		t.Fatalf("same sha: %v", err)
	}
	if rec2.FinalPath != rec1.FinalPath {
		// same path is expected when same SHA
		if !fileExists(rec2.FinalPath) {
			t.Fatalf("missing final")
		}
	}

	// Different content -> deterministic suffix path.
	mu.Lock()
	body = other
	mu.Unlock()
	rec3, err := m.Download(context.Background(), "work-c3", candidate(srv.URL+"/3"), "conflict.pdf", openCreds())
	if err != nil {
		t.Fatalf("diff sha: %v", err)
	}
	if rec3.FinalPath == rec1.FinalPath {
		t.Fatalf("expected conflict rename, still %s", rec3.FinalPath)
	}
	if !strings.Contains(filepath.Base(rec3.FinalPath), "-") {
		t.Fatalf("expected suffix name, got %s", rec3.FinalPath)
	}
}

func TestRecover(t *testing.T) {
	repo := newMemRepo()
	root := t.TempDir()
	temp := filepath.Join(root, "a.pdf.tmp")
	_ = os.WriteFile(temp, []byte("%PDF-1.4\n%%EOF\n"), 0o600)
	now := time.Now().UTC()
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: "r1", WorkID: "w", CandidateURL: "http://x", Status: domain.DownloadDownloading,
		TemporaryPath: temp, FinalPath: filepath.Join(root, "a.pdf"), Offset: 1, UpdatedAt: now,
	})
	_ = repo.SaveDownload(context.Background(), domain.DownloadRecord{
		ID: "r0", WorkID: "w", CandidateURL: "http://y", Status: domain.DownloadQueued,
		FinalPath: filepath.Join(root, "b.pdf"), UpdatedAt: now.Add(-time.Minute),
	})

	m, err := New(Config{Root: root, MaxBytes: 1 << 20, Concurrency: 1}, http.DefaultClient, repo, okValidator{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	list, err := m.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("len=%d", len(list))
	}
	// stable order by UpdatedAt then ID: r0 then r1
	if list[0].ID != "r0" || list[1].ID != "r1" {
		t.Fatalf("order=%s,%s", list[0].ID, list[1].ID)
	}
	if list[1].Status != domain.DownloadFailed || list[1].ErrorCode != "interrupted" {
		t.Fatalf("r1=%+v", list[1])
	}
	if list[0].Status != domain.DownloadFailed || list[0].ErrorCode != "interrupted" {
		t.Fatalf("queued transfer left running after restart: %+v", list[0])
	}
	// offset reconciled to temp size
	if list[1].Offset != int64(len([]byte("%PDF-1.4\n%%EOF\n"))) {
		t.Fatalf("offset=%d", list[1].Offset)
	}
}

func TestSubmitBoundedAndClose(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()

	m := testManager(t, srv.Client(), nil, nil, 0)
	ch, err := m.Submit(context.Background(), "work-s", candidate(srv.URL), "sub.pdf", openCreds())
	if err != nil {
		t.Fatal(err)
	}
	// Not reading immediately should not leak/block forever because buffer=1.
	time.Sleep(50 * time.Millisecond)
	res := <-ch
	if res.Err != nil {
		t.Fatalf("submit result: %v", res.Err)
	}
	if res.Record.Status != domain.DownloadCompleted {
		t.Fatalf("status=%s", res.Record.Status)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := m.Submit(context.Background(), "work-s2", candidate(srv.URL), "sub2.pdf", openCreds()); err == nil {
		t.Fatal("expected error on submit after close")
	}
}

func TestPolicyDeniedEmptyURL(t *testing.T) {
	m := testManager(t, http.DefaultClient, nil, nil, 0)
	_, err := m.Download(context.Background(), "w", domain.FullTextCandidate{
		Provider: domain.ProviderArXiv,
		Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
		Auth:     domain.AuthNone,
	}, "x.pdf", openCreds())
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}

func TestNewConfigValidation(t *testing.T) {
	repo := newMemRepo()
	if _, err := New(Config{}, nil, repo, nil); err == nil {
		t.Fatal("expected root error")
	}
	if _, err := New(Config{Root: t.TempDir(), MaxBytes: 0, Concurrency: 1}, nil, repo, nil); err == nil {
		t.Fatal("expected max bytes error")
	}
	if _, err := New(Config{Root: t.TempDir(), MaxBytes: 1, Concurrency: 0}, nil, repo, nil); err == nil {
		t.Fatal("expected concurrency error")
	}
}

// Ensure unused imports compile in edge tooling.
var _ = io.EOF
var _ = errors.New
