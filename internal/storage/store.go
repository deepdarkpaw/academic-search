// Package storage provides SQLite-backed cache and download state persistence.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Store is the SQLite-backed cache and download repository.
type Store struct {
	db            *gorm.DB
	sqlDB         *sql.DB
	maxCacheBytes int64
	accessSeq     atomic.Int64

	mu     sync.RWMutex
	closed bool
}

// CleanupResult reports how many cache rows were removed during cleanup.
type CleanupResult struct {
	ExpiredCache int64
	EvictedCache int64
}

// Open opens a pure-Go SQLite database at path and prepares cache/download tables.
// path must be non-empty and maxCacheBytes must be > 0.
func Open(path string, maxCacheBytes int64) (*Store, error) {
	if path == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "storage path is required")
	}
	if maxCacheBytes <= 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "max cache bytes must be greater than zero")
	}

	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, apperr.Wrap(apperr.CodeStorage, "create storage directory", err)
		}
	}

	// Use file DSN with busy timeout; pure-Go driver via glebarez/sqlite.
	dsn := path
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeStorage, "open sqlite database", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		_ = closeGorm(db)
		return nil, apperr.Wrap(apperr.CodeStorage, "get sql connection", err)
	}
	// SQLite does not handle concurrent writers well; serialize at the pool.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	pragmas := []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
		"PRAGMA journal_mode=WAL",
	}
	for _, pragma := range pragmas {
		if err := db.Exec(pragma).Error; err != nil {
			_ = sqlDB.Close()
			return nil, apperr.Wrap(apperr.CodeStorage, "apply sqlite pragma", err)
		}
	}

	if err := db.AutoMigrate(&cacheItem{}, &downloadItem{}, &researchRunItem{}, &researchJobItem{}, &researchRecordItem{}, &researchWorkItem{}, &researchStepItem{}); err != nil {
		_ = sqlDB.Close()
		return nil, apperr.Wrap(apperr.CodeStorage, "migrate storage schema", err)
	}

	store := &Store{
		db:            db,
		sqlDB:         sqlDB,
		maxCacheBytes: maxCacheBytes,
	}
	var maxAccess int64
	if err := db.Model(&cacheItem{}).Select("COALESCE(MAX(accessed_at), 0)").Scan(&maxAccess).Error; err != nil {
		_ = store.Close()
		return nil, apperr.Wrap(apperr.CodeStorage, "initialize cache access sequence", err)
	}
	store.accessSeq.Store(maxAccess)

	if _, err := store.Cleanup(context.Background(), time.Now().UTC()); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

// Close releases the underlying database connection.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.sqlDB == nil {
		return nil
	}
	if err := s.sqlDB.Close(); err != nil {
		return apperr.Wrap(apperr.CodeStorage, "close sqlite database", err)
	}
	return nil
}

// PutCache upserts a cache entry and enforces the configured byte capacity.
func (s *Store) PutCache(ctx context.Context, key string, provider domain.Provider, value []byte, ttl time.Duration) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if key == "" {
		return apperr.New(apperr.CodeInvalidArgument, "cache key is required")
	}
	if provider == "" {
		return apperr.New(apperr.CodeInvalidArgument, "cache provider is required")
	}
	if ttl <= 0 {
		return apperr.New(apperr.CodeInvalidArgument, "cache ttl must be greater than zero")
	}
	size := int64(len(value))
	if size > s.maxCacheBytes {
		return apperr.New(apperr.CodeInvalidArgument, "cache item exceeds max capacity")
	}

	payload := append([]byte(nil), value...)
	now := time.Now().UTC()
	nowUnix := now.UnixNano()
	item := cacheItem{
		Key:        key,
		Provider:   string(provider),
		Value:      payload,
		Size:       size,
		CreatedAt:  nowUnix,
		UpdatedAt:  nowUnix,
		AccessedAt: s.nextAccessStamp(),
		ExpiresAt:  now.Add(ttl).UnixNano(),
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing cacheItem
		findErr := tx.Select("key", "created_at").Where("key = ?", key).First(&existing).Error
		if findErr == nil {
			item.CreatedAt = existing.CreatedAt
		} else if !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return apperr.Wrap(apperr.CodeStorage, "lookup cache item", findErr)
		}

		if err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"provider", "value", "size", "updated_at", "accessed_at", "expires_at",
			}),
		}).Create(&item).Error; err != nil {
			return apperr.Wrap(apperr.CodeStorage, "upsert cache item", err)
		}

		if _, err := enforceCacheCapacity(tx, s.maxCacheBytes); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return mapStoreErr(err, "put cache")
	}
	return nil
}

// GetCache returns a defensive copy of a non-expired cache entry.
// Expired rows are deleted and reported as a miss.
func (s *Store) GetCache(ctx context.Context, key string) ([]byte, bool, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, false, err
	}
	if key == "" {
		return nil, false, apperr.New(apperr.CodeInvalidArgument, "cache key is required")
	}

	var item cacheItem
	err := s.db.WithContext(ctx).Where("key = ?", key).First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, apperr.Wrap(apperr.CodeStorage, "get cache item", err)
	}

	now := time.Now().UTC()
	nowUnix := now.UnixNano()
	if item.ExpiresAt <= nowUnix {
		if delErr := s.db.WithContext(ctx).Where("key = ?", key).Delete(&cacheItem{}).Error; delErr != nil {
			return nil, false, apperr.Wrap(apperr.CodeStorage, "delete expired cache item", delErr)
		}
		return nil, false, nil
	}

	if err := s.db.WithContext(ctx).Model(&cacheItem{}).
		Where("key = ?", key).
		Update("accessed_at", s.nextAccessStamp()).Error; err != nil {
		return nil, false, apperr.Wrap(apperr.CodeStorage, "touch cache accessed_at", err)
	}

	return append([]byte(nil), item.Value...), true, nil
}

// DeleteCache removes a cache entry by key.
func (s *Store) DeleteCache(ctx context.Context, key string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if key == "" {
		return apperr.New(apperr.CodeInvalidArgument, "cache key is required")
	}
	if err := s.db.WithContext(ctx).Where("key = ?", key).Delete(&cacheItem{}).Error; err != nil {
		return apperr.Wrap(apperr.CodeStorage, "delete cache item", err)
	}
	return nil
}

// Cleanup deletes expired cache rows then enforces max capacity.
func (s *Store) Cleanup(ctx context.Context, now time.Time) (CleanupResult, error) {
	if err := s.ensureOpen(); err != nil {
		return CleanupResult{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.UnixNano()

	var result CleanupResult
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("expires_at <= ?", nowUnix).Delete(&cacheItem{})
		if res.Error != nil {
			return apperr.Wrap(apperr.CodeStorage, "delete expired cache items", res.Error)
		}
		result.ExpiredCache = res.RowsAffected

		evicted, err := enforceCacheCapacity(tx, s.maxCacheBytes)
		if err != nil {
			return err
		}
		result.EvictedCache = evicted
		return nil
	})
	if err != nil {
		return CleanupResult{}, mapStoreErr(err, "cleanup cache")
	}
	return result, nil
}

// SaveDownload upserts a download record. Secrets must never be stored.
func (s *Store) SaveDownload(ctx context.Context, record domain.DownloadRecord) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if record.ID == "" {
		return apperr.New(apperr.CodeInvalidArgument, "download id is required")
	}
	if record.WorkID == "" {
		return apperr.New(apperr.CodeInvalidArgument, "download work id is required")
	}
	if record.CandidateURL == "" {
		return apperr.New(apperr.CodeInvalidArgument, "download candidate url is required")
	}
	if record.Status == "" {
		return apperr.New(apperr.CodeInvalidArgument, "download status is required")
	}
	if record.Offset < 0 {
		return apperr.New(apperr.CodeInvalidArgument, "download offset must be nonnegative")
	}
	if record.Length < 0 {
		return apperr.New(apperr.CodeInvalidArgument, "download length must be nonnegative")
	}

	updatedAt := record.UpdatedAt.UTC()
	if record.UpdatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	item := downloadItem{
		ID:            record.ID,
		WorkID:        record.WorkID,
		CandidateURL:  record.CandidateURL,
		Status:        string(record.Status),
		TemporaryPath: record.TemporaryPath,
		FinalPath:     record.FinalPath,
		Offset:        record.Offset,
		ETag:          record.ETag,
		Length:        record.Length,
		SHA256:        record.SHA256,
		ErrorCode:     record.ErrorCode,
		UpdatedAt:     updatedAt.UnixNano(),
	}

	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"work_id", "candidate_url", "status", "temporary_path", "final_path",
			"offset", "etag", "length", "sha256", "error_code", "updated_at",
		}),
	}).Create(&item).Error
	if err != nil {
		return apperr.Wrap(apperr.CodeStorage, "upsert download record", err)
	}
	return nil
}

// GetDownload loads a download record by id.
func (s *Store) GetDownload(ctx context.Context, id string) (domain.DownloadRecord, bool, error) {
	if err := s.ensureOpen(); err != nil {
		return domain.DownloadRecord{}, false, err
	}
	if id == "" {
		return domain.DownloadRecord{}, false, apperr.New(apperr.CodeInvalidArgument, "download id is required")
	}

	var item downloadItem
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.DownloadRecord{}, false, nil
	}
	if err != nil {
		return domain.DownloadRecord{}, false, apperr.Wrap(apperr.CodeStorage, "get download record", err)
	}
	return toDownloadRecord(item), true, nil
}

// ListIncompleteDownloads returns non-completed download records ordered by UpdatedAt then ID.
func (s *Store) ListIncompleteDownloads(ctx context.Context) ([]domain.DownloadRecord, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}

	incomplete := []string{
		string(domain.DownloadQueued),
		string(domain.DownloadResolving),
		string(domain.DownloadDownloading),
		string(domain.DownloadValidating),
		string(domain.DownloadFailed),
	}

	var items []downloadItem
	err := s.db.WithContext(ctx).
		Where("status IN ?", incomplete).
		Order("updated_at ASC, id ASC").
		Find(&items).Error
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeStorage, "list incomplete downloads", err)
	}

	out := make([]domain.DownloadRecord, 0, len(items))
	for _, item := range items {
		out = append(out, toDownloadRecord(item))
	}
	return out, nil
}

func (s *Store) ensureOpen() error {
	if s == nil {
		return apperr.New(apperr.CodeStorage, "store is nil")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.db == nil {
		return apperr.New(apperr.CodeStorage, "store is closed")
	}
	return nil
}

func (s *Store) nextAccessStamp() int64 {
	for {
		previous := s.accessSeq.Load()
		next := time.Now().UTC().UnixNano()
		if next <= previous {
			next = previous + 1
		}
		if s.accessSeq.CompareAndSwap(previous, next) {
			return next
		}
	}
}

func enforceCacheCapacity(tx *gorm.DB, maxBytes int64) (int64, error) {
	var total int64
	if err := tx.Model(&cacheItem{}).Select("COALESCE(SUM(size), 0)").Scan(&total).Error; err != nil {
		return 0, apperr.Wrap(apperr.CodeStorage, "sum cache size", err)
	}
	if total <= maxBytes {
		return 0, nil
	}

	var evicted int64
	for total > maxBytes {
		var victim cacheItem
		err := tx.Select("key", "size").
			Order("accessed_at ASC, created_at ASC, key ASC").
			Limit(1).
			First(&victim).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			break
		}
		if err != nil {
			return evicted, apperr.Wrap(apperr.CodeStorage, "select cache eviction victim", err)
		}
		res := tx.Where("key = ?", victim.Key).Delete(&cacheItem{})
		if res.Error != nil {
			return evicted, apperr.Wrap(apperr.CodeStorage, "evict cache item", res.Error)
		}
		if res.RowsAffected == 0 {
			break
		}
		evicted += res.RowsAffected
		total -= victim.Size
		if victim.Size <= 0 {
			// Defensive: avoid infinite loop on corrupt size metadata.
			if err := tx.Model(&cacheItem{}).Select("COALESCE(SUM(size), 0)").Scan(&total).Error; err != nil {
				return evicted, apperr.Wrap(apperr.CodeStorage, "recompute cache size", err)
			}
		}
	}
	return evicted, nil
}

func toDownloadRecord(item downloadItem) domain.DownloadRecord {
	return domain.DownloadRecord{
		ID:            item.ID,
		WorkID:        item.WorkID,
		CandidateURL:  item.CandidateURL,
		Status:        domain.DownloadStatus(item.Status),
		TemporaryPath: item.TemporaryPath,
		FinalPath:     item.FinalPath,
		Offset:        item.Offset,
		ETag:          item.ETag,
		Length:        item.Length,
		SHA256:        item.SHA256,
		ErrorCode:     item.ErrorCode,
		UpdatedAt:     time.Unix(0, item.UpdatedAt).UTC(),
	}
}

func mapStoreErr(err error, op string) error {
	if err == nil {
		return nil
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		return err
	}
	return apperr.Wrap(apperr.CodeStorage, op, err)
}

func closeGorm(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// String helps debugging without exposing payloads.
func (s *Store) String() string {
	if s == nil {
		return "Store<nil>"
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("Store{maxCacheBytes=%d,closed=%v}", s.maxCacheBytes, s.closed)
}
