package download

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/storage"
)

// Even a readable partial with an earlier EOF marker is not the complete file.
func TestShortRangeCannotPublishAndResumesAcrossRestart(t *testing.T) {
	pdf := fixturePDF()
	full := append(bytes.Clone(pdf), []byte("\n% final revision\n%%EOF\n")...)
	const etag = `"same-object"`
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("expected identity representation")
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("ETag", etag)
		start, end := 0, len(pdf)
		if hits.Add(1) > 1 {
			if r.Header.Get("If-Range") != etag || r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", len(pdf)) {
				t.Errorf("bad restart headers: %v", r.Header)
			}
			start, end = len(pdf), len(full)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, len(full)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(full[start:end])
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := Config{Root: root, MaxBytes: 1 << 20, Concurrency: 1, MaxRetries: 1, AllowPrivateNetworks: true}
	for attempt := 0; attempt < 2; attempt++ {
		repo, err := storage.Open(filepath.Join(root, "audit.db"), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		m, err := New(cfg, srv.Client(), repo, okValidator{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		rec, downloadErr := m.Download(t.Context(), "paper", candidate(srv.URL), "review.pdf", nil)
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		if err := repo.Close(); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			if apperr.CodeOf(downloadErr) != apperr.CodeInterrupted || rec.Status != domain.DownloadFailed || fileExists(rec.FinalPath) || !fileExists(rec.TemporaryPath) || rec.Offset != int64(len(pdf)) {
				t.Fatalf("incomplete range was not kept for resume: %+v, %v", rec, downloadErr)
			}
		} else {
			got, err := os.ReadFile(rec.FinalPath)
			if err != nil || downloadErr != nil || !bytes.Equal(got, full) || rec.Status != domain.DownloadCompleted {
				t.Fatalf("resumed record=%+v, download=%v file=%v", rec, downloadErr, err)
			}
		}
	}
}

func TestChangedValidatorsAndLengthAreRejected(t *testing.T) {
	for _, tag := range []string{"unquoted", `W/"version"`, `"a" "b"`, `"spaces inside"`} {
		if isStrongETag(tag) {
			t.Errorf("accepted malformed ETag %q", tag)
		}
	}
	rec := domain.DownloadRecord{Offset: 20, Length: 40, ETag: `"old"`}
	for _, tc := range []struct {
		contentRange, tag string
		size              int64
	}{
		{"bytes 20-39/40", `W/"old"`, 20},
		{"bytes 20-39/41", `"old"`, 20},
		{"bytes 20-39/*", `"old"`, 20},
		{"bytes 20-25/40", `"old"`, 20},
	} {
		resp := &http.Response{Header: http.Header{}, ContentLength: tc.size}
		resp.Header.Set("Content-Range", tc.contentRange)
		resp.Header.Set("ETag", tc.tag)
		if _, err := validatePartial(resp, 20, &rec); apperr.CodeOf(err) != apperr.CodeChangedRemote {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func Test416ChangedEntityMustRestart(t *testing.T) {
	pdf := fixturePDF()
	other := bytes.Replace(pdf, []byte("(A)"), []byte("(B)"), 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"new"`)
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(pdf)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(other)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 0)
	path := filepath.Join(m.root, "same.pdf")
	id := recordID("work", srv.URL, path)
	temp := partialPath(m.root, id)
	if err := os.WriteFile(temp, pdf, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.repo.SaveDownload(t.Context(), domain.DownloadRecord{ID: id, WorkID: "work", CandidateURL: srv.URL, FinalPath: path, TemporaryPath: temp, Offset: int64(len(pdf)), Length: int64(len(pdf)), ETag: `"old"`, Status: domain.DownloadFailed}); err != nil {
		t.Fatal(err)
	}
	rec, err := m.Download(t.Context(), "work", candidate(srv.URL), "same.pdf", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(rec.FinalPath)
	if err != nil || !bytes.Equal(got, other) || rec.ETag != `"new"` {
		t.Fatalf("reused old version: %+v %v", rec, err)
	}
}

func TestSameFilenameCannotConsumeAnotherRecordsPartial(t *testing.T) {
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 0)
	path := filepath.Join(m.root, "shared.pdf")
	otherID := recordID("work-b", srv.URL+"/other", path)
	partial := partialPath(m.root, otherID)
	for _, p := range []string{partial, path + ".tmp"} {
		if err := os.WriteFile(p, pdf[:100], 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Download(t.Context(), "work-a", candidate(srv.URL), "shared.pdf", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{partial, path + ".tmp"} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, pdf[:100]) {
			t.Fatalf("unrelated partial changed: %v", err)
		}
	}
}

func TestDifferentReadableFileIsNotACacheHit(t *testing.T) {
	pdf := fixturePDF()
	other := bytes.Replace(pdf, []byte("(A)"), []byte("(B)"), 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, NewPDFValidator(), 0)
	first, err := m.Download(t.Context(), "same", candidate(srv.URL), "test.pdf", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.FinalPath, other, 0600); err != nil {
		t.Fatal(err)
	}
	second, err := m.Download(t.Context(), "same", candidate(srv.URL), "test.pdf", nil)
	if err != nil || second.FinalPath == first.FinalPath {
		t.Fatalf("returned another paper: %+v %v", second, err)
	}
	for path, want := range map[string][]byte{first.FinalPath: other, second.FinalPath: pdf} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("wrong paper at %s", path)
		}
	}
}

func TestSynchronousDownloadsRespectConcurrency(t *testing.T) {
	var active, peak atomic.Int32
	pdf := fixturePDF()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for x := peak.Load(); x < n && !peak.CompareAndSwap(x, n); x = peak.Load() {
		}
		time.Sleep(25 * time.Millisecond)
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer srv.Close()
	m := testManager(t, srv.Client(), nil, nil, 0) // two workers
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var group sync.WaitGroup
	for i := range 6 {
		group.Go(func() {
			name := fmt.Sprintf("paper-%d.pdf", i)
			if _, err := m.Download(ctx, name, candidate(srv.URL), name, nil); err != nil {
				t.Errorf("download: %v", err)
			}
		})
	}
	group.Wait()
	if peak.Load() > 2 {
		t.Fatalf("synchronous requests bypassed concurrency: %d", peak.Load())
	}
}
