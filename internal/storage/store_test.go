package storage

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func openTestStore(t *testing.T, maxBytes int64) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	store, err := Open(path, maxBytes)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, path
}

func TestOpenValidation(t *testing.T) {
	if _, err := Open("", 1024); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty path code = %v, err = %v", apperr.CodeOf(err), err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "x.db"), 0); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("zero max code = %v, err = %v", apperr.CodeOf(err), err)
	}
}

func TestCacheOpenCloseReopenPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persist.db")
	store, err := Open(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	payload := []byte("hello-cache")
	if err := store.PutCache(ctx, "k1", domain.ProviderCrossref, payload, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store2, err := Open(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	got, found, err := store2.GetCache(ctx, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("expected cache hit after reopen")
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}
}

func TestCacheTTLMissAndDelete(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	ctx := context.Background()

	if err := store.PutCache(ctx, "ttl", domain.ProviderOpenAlex, []byte("v"), 30*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	got, found, err := store.GetCache(ctx, "ttl")
	if err != nil {
		t.Fatal(err)
	}
	if found || got != nil {
		t.Fatalf("expected TTL miss, found=%v got=%q", found, got)
	}

	if err := store.PutCache(ctx, "del", domain.ProviderArXiv, []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteCache(ctx, "del"); err != nil {
		t.Fatal(err)
	}
	_, found, err = store.GetCache(ctx, "del")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("expected miss after DeleteCache")
	}
}

func TestCacheUpsertAndDefensiveCopy(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	ctx := context.Background()

	src := []byte("original")
	if err := store.PutCache(ctx, "copy", domain.ProviderIEEE, src, time.Hour); err != nil {
		t.Fatal(err)
	}
	src[0] = 'X'

	got, found, err := store.GetCache(ctx, "copy")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if string(got) != "original" {
		t.Fatalf("defensive put copy failed: %q", got)
	}
	got[0] = 'Y'
	got2, found, err := store.GetCache(ctx, "copy")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if string(got2) != "original" {
		t.Fatalf("defensive get copy failed: %q", got2)
	}

	if err := store.PutCache(ctx, "copy", domain.ProviderIEEE, []byte("updated"), time.Hour); err != nil {
		t.Fatal(err)
	}
	got3, found, err := store.GetCache(ctx, "copy")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if string(got3) != "updated" {
		t.Fatalf("upsert failed: %q", got3)
	}
}

func TestCacheLRUEviction(t *testing.T) {
	// Capacity fits two 4-byte items only.
	store, _ := openTestStore(t, 8)
	ctx := context.Background()

	if err := store.PutCache(ctx, "a", domain.ProviderCrossref, []byte("aaaa"), time.Hour); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := store.PutCache(ctx, "b", domain.ProviderCrossref, []byte("bbbb"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// Touch a so b becomes the oldest by accessed_at.
	if _, found, err := store.GetCache(ctx, "a"); err != nil || !found {
		t.Fatalf("touch a: found=%v err=%v", found, err)
	}
	time.Sleep(5 * time.Millisecond)

	if err := store.PutCache(ctx, "c", domain.ProviderCrossref, []byte("cccc"), time.Hour); err != nil {
		t.Fatal(err)
	}

	if _, found, err := store.GetCache(ctx, "b"); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("expected b to be evicted")
	}
	for _, key := range []string{"a", "c"} {
		if _, found, err := store.GetCache(ctx, key); err != nil || !found {
			t.Fatalf("expected %s present, found=%v err=%v", key, found, err)
		}
	}
}

func TestStartupCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startup.db")
	store, err := Open(path, 8)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.PutCache(ctx, "old", domain.ProviderOpenAlex, []byte("old!"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.PutCache(ctx, "keep", domain.ProviderOpenAlex, []byte("keep"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// Force over-capacity without eviction by writing raw rows if needed:
	// PutCache already enforces capacity, so seed extra via a second open path
	// using direct insert after close is complex; instead fill to capacity then
	// put expired-only and verify reopen cleanup of expired.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)

	store2, err := Open(path, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	if _, found, err := store2.GetCache(ctx, "old"); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("expired item should be removed on startup")
	}
	if _, found, err := store2.GetCache(ctx, "keep"); err != nil || !found {
		t.Fatalf("keep should remain, found=%v err=%v", found, err)
	}
}

func TestStartupCapacityEnforcement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cap.db")
	store, err := Open(path, 12)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, key := range []string{"x", "y", "z"} {
		payload := bytes.Repeat([]byte{byte('a' + i)}, 4)
		if err := store.PutCache(ctx, key, domain.ProviderArXiv, payload, time.Hour); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Millisecond)
	}
	// With max=12, all three 4-byte items fit.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen with max=8 so one oldest item is evicted.
	store2, err := Open(path, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	if _, found, err := store2.GetCache(ctx, "x"); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("oldest item x should be evicted on startup")
	}
	for _, key := range []string{"y", "z"} {
		if _, found, err := store2.GetCache(ctx, key); err != nil || !found {
			t.Fatalf("expected %s present after capacity cleanup, found=%v err=%v", key, found, err)
		}
	}
}

func TestMaxItemRejection(t *testing.T) {
	store, _ := openTestStore(t, 4)
	err := store.PutCache(context.Background(), "big", domain.ProviderCrossref, []byte("12345"), time.Hour)
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %v, err = %v", apperr.CodeOf(err), err)
	}
}

func TestCleanupCounts(t *testing.T) {
	store, _ := openTestStore(t, 8)
	ctx := context.Background()
	if err := store.PutCache(ctx, "e1", domain.ProviderCrossref, []byte("1111"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := store.PutCache(ctx, "e2", domain.ProviderCrossref, []byte("2222"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	// After expiry, insert two live items that fit, then one more that forces eviction once expired are gone.
	// First cleanup expired.
	res, err := store.Cleanup(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if res.ExpiredCache != 2 {
		t.Fatalf("ExpiredCache = %d, want 2", res.ExpiredCache)
	}

	if err := store.PutCache(ctx, "l1", domain.ProviderCrossref, []byte("aaaa"), time.Hour); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Millisecond)
	if err := store.PutCache(ctx, "l2", domain.ProviderCrossref, []byte("bbbb"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// Manually inflate by putting third item which triggers eviction inside PutCache.
	if err := store.PutCache(ctx, "l3", domain.ProviderCrossref, []byte("cccc"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// Capacity already enforced; Cleanup should report 0 further evictions.
	res2, err := store.Cleanup(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if res2.ExpiredCache != 0 {
		t.Fatalf("unexpected expired: %d", res2.ExpiredCache)
	}
}

func TestDownloadRoundTripAndList(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	ctx := context.Background()

	now := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	rec := domain.DownloadRecord{
		ID:            "dl-1",
		WorkID:        "work-1",
		CandidateURL:  "https://example.com/a.pdf",
		Status:        domain.DownloadDownloading,
		TemporaryPath: "a.pdf.tmp",
		FinalPath:     "a.pdf",
		Offset:        100,
		ETag:          `"abc"`,
		Length:        500,
		SHA256:        "deadbeef",
		ErrorCode:     "",
		UpdatedAt:     now,
	}
	if err := store.SaveDownload(ctx, rec); err != nil {
		t.Fatal(err)
	}

	got, found, err := store.GetDownload(ctx, "dl-1")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if got.ID != rec.ID || got.WorkID != rec.WorkID || got.CandidateURL != rec.CandidateURL {
		t.Fatalf("identity mismatch: %+v", got)
	}
	if got.Status != rec.Status || got.TemporaryPath != rec.TemporaryPath || got.FinalPath != rec.FinalPath {
		t.Fatalf("paths/status mismatch: %+v", got)
	}
	if got.Offset != rec.Offset || got.ETag != rec.ETag || got.Length != rec.Length || got.SHA256 != rec.SHA256 {
		t.Fatalf("transfer fields mismatch: %+v", got)
	}
	if !got.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", got.UpdatedAt, now)
	}

	// Upsert status and zero UpdatedAt => now.
	rec.Status = domain.DownloadFailed
	rec.ErrorCode = string(apperr.CodeChangedRemote)
	rec.UpdatedAt = time.Time{}
	if err := store.SaveDownload(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, found, err = store.GetDownload(ctx, "dl-1")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if got.Status != domain.DownloadFailed || got.ErrorCode != string(apperr.CodeChangedRemote) {
		t.Fatalf("upsert failed: %+v", got)
	}
	if got.UpdatedAt.IsZero() || time.Since(got.UpdatedAt) > time.Minute {
		t.Fatalf("UpdatedAt not set on zero: %v", got.UpdatedAt)
	}

	// Completed should be excluded from incomplete list.
	completed := domain.DownloadRecord{
		ID:           "dl-2",
		WorkID:       "work-2",
		CandidateURL: "https://example.com/b.pdf",
		Status:       domain.DownloadCompleted,
		UpdatedAt:    now.Add(time.Hour),
	}
	if err := store.SaveDownload(ctx, completed); err != nil {
		t.Fatal(err)
	}
	queued := domain.DownloadRecord{
		ID:           "dl-0",
		WorkID:       "work-0",
		CandidateURL: "https://example.com/c.pdf",
		Status:       domain.DownloadQueued,
		UpdatedAt:    now.Add(-time.Hour),
	}
	if err := store.SaveDownload(ctx, queued); err != nil {
		t.Fatal(err)
	}

	list, err := store.ListIncompleteDownloads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2: %+v", len(list), list)
	}
	if list[0].ID != "dl-0" || list[1].ID != "dl-1" {
		t.Fatalf("order incorrect: %s, %s", list[0].ID, list[1].ID)
	}
	for _, item := range list {
		if item.Status == domain.DownloadCompleted {
			t.Fatal("completed must be excluded")
		}
	}
}

func TestDownloadValidation(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	ctx := context.Background()
	base := domain.DownloadRecord{
		ID: "id", WorkID: "w", CandidateURL: "u", Status: domain.DownloadQueued,
	}
	cases := []domain.DownloadRecord{
		{WorkID: "w", CandidateURL: "u", Status: domain.DownloadQueued},
		{ID: "id", CandidateURL: "u", Status: domain.DownloadQueued},
		{ID: "id", WorkID: "w", Status: domain.DownloadQueued},
		{ID: "id", WorkID: "w", CandidateURL: "u"},
		{ID: "id", WorkID: "w", CandidateURL: "u", Status: domain.DownloadQueued, Offset: -1},
		{ID: "id", WorkID: "w", CandidateURL: "u", Status: domain.DownloadQueued, Length: -1},
	}
	for i, rec := range cases {
		if err := store.SaveDownload(ctx, rec); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("case %d: code=%v err=%v base=%+v", i, apperr.CodeOf(err), err, base)
		}
	}
}

func TestCloseSafety(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Second close is fine.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.PutCache(ctx, "k", domain.ProviderCrossref, []byte("v"), time.Hour); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("PutCache after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if _, _, err := store.GetCache(ctx, "k"); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("GetCache after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if err := store.DeleteCache(ctx, "k"); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("DeleteCache after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if _, err := store.Cleanup(ctx, time.Now()); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("Cleanup after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if err := store.SaveDownload(ctx, domain.DownloadRecord{
		ID: "x", WorkID: "w", CandidateURL: "u", Status: domain.DownloadQueued,
	}); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("SaveDownload after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if _, _, err := store.GetDownload(ctx, "x"); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("GetDownload after close code=%v err=%v", apperr.CodeOf(err), err)
	}
	if _, err := store.ListIncompleteDownloads(ctx); apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("ListIncomplete after close code=%v err=%v", apperr.CodeOf(err), err)
	}
}

func TestConcurrentCacheWrites(t *testing.T) {
	store, _ := openTestStore(t, 1<<20)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const workers = 16
	const perWorker = 20
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				key := fmt.Sprintf("k-%d-%d", worker, i)
				val := bytes.Repeat([]byte{byte(worker), byte(i)}, 8)
				if err := store.PutCache(ctx, key, domain.ProviderCrossref, val, time.Hour); err != nil {
					errCh <- err
					return
				}
				if _, _, err := store.GetCache(ctx, key); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent cache write failed: %v", err)
	}
}

func TestPutCacheValidation(t *testing.T) {
	store, _ := openTestStore(t, 64)
	ctx := context.Background()
	if err := store.PutCache(ctx, "", domain.ProviderCrossref, []byte("v"), time.Hour); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty key: %v", err)
	}
	if err := store.PutCache(ctx, "k", "", []byte("v"), time.Hour); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty provider: %v", err)
	}
	if err := store.PutCache(ctx, "k", domain.ProviderCrossref, []byte("v"), 0); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("zero ttl: %v", err)
	}
}
