package storage

// cacheItem is the persisted cache row.
// Timestamps are Unix nanoseconds for deterministic LRU ordering under SQLite.
type cacheItem struct {
	Key        string `gorm:"column:key;primaryKey;size:512"`
	Provider   string `gorm:"column:provider;index;not null;size:64"`
	Value      []byte `gorm:"column:value;type:blob;not null"`
	Size       int64  `gorm:"column:size;not null"`
	CreatedAt  int64  `gorm:"column:created_at;index;not null"`
	UpdatedAt  int64  `gorm:"column:updated_at;not null"`
	AccessedAt int64  `gorm:"column:accessed_at;index;not null"`
	ExpiresAt  int64  `gorm:"column:expires_at;index;not null"`
}

func (cacheItem) TableName() string { return "cache_items" }

// downloadItem is the persisted download record row.
// UpdatedAt is Unix nanoseconds for stable ordering.
type downloadItem struct {
	ID            string `gorm:"column:id;primaryKey;size:128"`
	WorkID        string `gorm:"column:work_id;index;not null;size:256"`
	CandidateURL  string `gorm:"column:candidate_url;not null"`
	Status        string `gorm:"column:status;index;not null;size:32"`
	TemporaryPath string `gorm:"column:temporary_path"`
	FinalPath     string `gorm:"column:final_path"`
	Offset        int64  `gorm:"column:offset;not null"`
	ETag          string `gorm:"column:etag"`
	Length        int64  `gorm:"column:length;not null"`
	SHA256        string `gorm:"column:sha256"`
	ErrorCode     string `gorm:"column:error_code"`
	UpdatedAt     int64  `gorm:"column:updated_at;index;not null"`
}

func (downloadItem) TableName() string { return "download_records" }
