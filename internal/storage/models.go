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

type researchRunItem struct {
	ID             string `gorm:"column:id;primaryKey;size:64"`
	IdempotencyKey string `gorm:"column:idempotency_key;uniqueIndex;size:128"`
	RequestJSON    []byte `gorm:"column:request_json;type:blob;not null"`
	RequestHash    string `gorm:"column:request_hash;index;not null;size:64"`
	PlannerVersion string `gorm:"column:planner_version;not null;size:16"`
	State          string `gorm:"column:state;index;not null;size:32"`
	Sort           string `gorm:"column:sort;not null;size:16"`
	Scanned        int    `gorm:"column:scanned;not null"`
	Accepted       int    `gorm:"column:accepted;not null"`
	UniqueWorks    int    `gorm:"column:unique_works;not null"`
	MaxRecords     int    `gorm:"column:max_records;not null"`
	ExpiresAt      int64  `gorm:"column:expires_at;index;not null"`
	CreatedAt      int64  `gorm:"column:created_at;not null"`
	UpdatedAt      int64  `gorm:"column:updated_at;index;not null"`
	LastError      string `gorm:"column:last_error"`
}

func (researchRunItem) TableName() string { return "research_runs" }

type researchJobItem struct {
	ID           string   `gorm:"column:id;primaryKey;size:160"`
	RunID        string   `gorm:"column:run_id;index;not null;size:64"`
	Provider     string   `gorm:"column:provider;index;not null;size:32"`
	QueryVariant string   `gorm:"column:query_variant;not null"`
	PartitionKey string   `gorm:"column:partition_key;not null;size:64"`
	VenueISSNs   []string `gorm:"column:venue_issns;serializer:json;type:text"`
	FromYear     int      `gorm:"column:from_year;not null"`
	ToYear       int      `gorm:"column:to_year;not null"`
	InputCursor  string   `gorm:"column:input_cursor"`
	NextCursor   string   `gorm:"column:next_cursor"`
	State        string   `gorm:"column:state;index;not null;size:32"`
	Scanned      int      `gorm:"column:scanned;not null"`
	Accepted     int      `gorm:"column:accepted;not null"`
	Total        int64    `gorm:"column:total;not null"`
	RetryCount   int      `gorm:"column:retry_count;not null"`
	LastError    string   `gorm:"column:last_error"`
	UpdatedAt    int64    `gorm:"column:updated_at;not null"`
}

func (researchJobItem) TableName() string { return "research_jobs" }

type researchRecordItem struct {
	ID          string `gorm:"column:id;primaryKey;size:160"`
	RunID       string `gorm:"column:run_id;index;not null;size:64"`
	JobID       string `gorm:"column:job_id;index;not null;size:160"`
	Provider    string `gorm:"column:provider;not null;size:32"`
	OriginalID  string `gorm:"column:original_id;not null;size:256"`
	DOI         string `gorm:"column:doi;index;size:256"`
	WorkJSON    []byte `gorm:"column:work_json;type:blob;not null"`
	PayloadHash string `gorm:"column:payload_hash;not null;size:64"`
	CreatedAt   int64  `gorm:"column:created_at;not null"`
}

func (researchRecordItem) TableName() string { return "research_provider_records" }

type researchWorkItem struct {
	ID          string `gorm:"column:id;primaryKey;size:160"`
	RunID       string `gorm:"column:run_id;uniqueIndex:uidx_research_work;not null;size:64"`
	WorkKey     string `gorm:"column:work_key;uniqueIndex:uidx_research_work;not null;size:256"`
	DOI         string `gorm:"column:doi;index;size:256"`
	Title       string `gorm:"column:title;not null"`
	Year        int    `gorm:"column:year;not null"`
	Citations   int64  `gorm:"column:citations;not null"`
	SortKey     string `gorm:"column:sort_key;index;not null;size:512"`
	WorkJSON    []byte `gorm:"column:work_json;type:blob;not null"`
	SourceCount int    `gorm:"column:source_count;not null"`
	UpdatedAt   int64  `gorm:"column:updated_at;not null"`
}

func (researchWorkItem) TableName() string { return "research_works" }

type researchStepItem struct {
	ID          string `gorm:"column:id;primaryKey;size:160"`
	RunID       string `gorm:"column:run_id;uniqueIndex:uidx_research_step;not null;size:64"`
	StepID      string `gorm:"column:step_id;uniqueIndex:uidx_research_step;not null;size:64"`
	Requests    int    `gorm:"column:requests;not null"`
	Scanned     int    `gorm:"column:scanned;not null"`
	Accepted    int    `gorm:"column:accepted;not null"`
	UniqueWorks int    `gorm:"column:unique_works;not null"`
	ResultJSON  []byte `gorm:"column:result_json;type:blob;not null"`
	CreatedAt   int64  `gorm:"column:created_at;not null"`
}

func (researchStepItem) TableName() string { return "research_steps" }
