package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ResearchRun is the durable research session snapshot.
type ResearchRun struct {
	ID             string
	IdempotencyKey string
	RequestJSON    []byte
	RequestHash    string
	PlannerVersion string
	State          string
	Sort           string
	Scanned        int
	Accepted       int
	UniqueWorks    int
	MaxRecords     int
	ExpiresAt      time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastError      string
}

// ResearchJob is one provider/query/partition unit of work.
type ResearchJob struct {
	ID           string
	RunID        string
	Provider     domain.Provider
	QueryVariant string
	PartitionKey string
	VenueISSNs   []string
	FromYear     int
	ToYear       int
	InputCursor  string
	NextCursor   string
	State        string
	Scanned      int
	Accepted     int
	Total        int64
	RetryCount   int
	LastError    string
	UpdatedAt    time.Time
}

// ResearchStepResult is the cached output of one continue call.
type ResearchStepResult struct {
	Requests    int
	Scanned     int
	Accepted    int
	UniqueWorks int
	ResultJSON  []byte
}

// PutResearchRun inserts or updates a run row.
func (s *Store) PutResearchRun(ctx context.Context, run ResearchRun) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(run.ID) == "" {
		return apperr.New(apperr.CodeInvalidArgument, "research run id is required")
	}
	item := researchRunFromDomain(run)
	return mapStoreErr(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&item).Error, "save research run")
}

// GetResearchRun loads one run by ID.
func (s *Store) GetResearchRun(ctx context.Context, id string) (ResearchRun, bool, error) {
	if err := s.ensureOpen(); err != nil {
		return ResearchRun{}, false, err
	}
	var item researchRunItem
	err := s.db.WithContext(ctx).First(&item, "id = ?", strings.TrimSpace(id)).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ResearchRun{}, false, nil
	}
	if err != nil {
		return ResearchRun{}, false, mapStoreErr(err, "load research run")
	}
	return researchRunToDomain(item), true, nil
}

// GetResearchRunByIdempotency loads a run by caller key.
func (s *Store) GetResearchRunByIdempotency(ctx context.Context, key string) (ResearchRun, bool, error) {
	if err := s.ensureOpen(); err != nil {
		return ResearchRun{}, false, err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return ResearchRun{}, false, nil
	}
	var item researchRunItem
	err := s.db.WithContext(ctx).First(&item, "idempotency_key = ?", key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ResearchRun{}, false, nil
	}
	if err != nil {
		return ResearchRun{}, false, mapStoreErr(err, "load research run by idempotency")
	}
	return researchRunToDomain(item), true, nil
}

// ListResearchJobs returns jobs for a run in stable ID order.
func (s *Store) ListResearchJobs(ctx context.Context, runID string) ([]ResearchJob, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	var items []researchJobItem
	if err := s.db.WithContext(ctx).Where("run_id = ?", runID).Order("id ASC").Find(&items).Error; err != nil {
		return nil, mapStoreErr(err, "list research jobs")
	}
	out := make([]ResearchJob, 0, len(items))
	for _, item := range items {
		out = append(out, researchJobToDomain(item))
	}
	return out, nil
}

// ReplaceResearchJobs overwrites the job list for a run.
func (s *Store) ReplaceResearchJobs(ctx context.Context, runID string, jobs []ResearchJob) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	return mapStoreErr(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("run_id = ?", runID).Delete(&researchJobItem{}).Error; err != nil {
			return err
		}
		for _, job := range jobs {
			item := researchJobFromDomain(job)
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
		}
		return nil
	}), "replace research jobs")
}

// PutResearchJob upserts one job.
func (s *Store) PutResearchJob(ctx context.Context, job ResearchJob) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	item := researchJobFromDomain(job)
	return mapStoreErr(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&item).Error, "save research job")
}

// PutResearchStep stores an idempotent continue result.
func (s *Store) PutResearchStep(ctx context.Context, runID, stepID string, result ResearchStepResult) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	item := researchStepItem{
		ID:          runID + ":" + stepID,
		RunID:       runID,
		StepID:      stepID,
		Requests:    result.Requests,
		Scanned:     result.Scanned,
		Accepted:    result.Accepted,
		UniqueWorks: result.UniqueWorks,
		ResultJSON:  append([]byte(nil), result.ResultJSON...),
		CreatedAt:   time.Now().UTC().UnixNano(),
	}
	return mapStoreErr(s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&item).Error, "save research step")
}

// GetResearchStep returns a previously completed step.
func (s *Store) GetResearchStep(ctx context.Context, runID, stepID string) (ResearchStepResult, bool, error) {
	if err := s.ensureOpen(); err != nil {
		return ResearchStepResult{}, false, err
	}
	var item researchStepItem
	err := s.db.WithContext(ctx).First(&item, "run_id = ? AND step_id = ?", runID, stepID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ResearchStepResult{}, false, nil
	}
	if err != nil {
		return ResearchStepResult{}, false, mapStoreErr(err, "load research step")
	}
	return ResearchStepResult{
		Requests:    item.Requests,
		Scanned:     item.Scanned,
		Accepted:    item.Accepted,
		UniqueWorks: item.UniqueWorks,
		ResultJSON:  append([]byte(nil), item.ResultJSON...),
	}, true, nil
}

// IngestResearchWorks persists raw records and merges unique works for a job page.
func (s *Store) IngestResearchWorks(ctx context.Context, runID, jobID string, providerName domain.Provider, works []domain.Work) (accepted, uniqueDelta int, err error) {
	if err := s.ensureOpen(); err != nil {
		return 0, 0, err
	}
	now := time.Now().UTC().UnixNano()
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, work := range works {
			cloned := domain.MergeWork(work, domain.Work{})
			raw, merr := json.Marshal(cloned)
			if merr != nil {
				return merr
			}
			sum := sha256.Sum256(raw)
			hash := hex.EncodeToString(sum[:])
			originalID := strings.TrimSpace(cloned.ID)
			if originalID == "" {
				originalID = cloned.DOI
			}
			if originalID == "" {
				originalID = hash
			}
			rec := researchRecordItem{
				ID:          runID + ":" + string(providerName) + ":" + hash,
				RunID:       runID,
				JobID:       jobID,
				Provider:    string(providerName),
				OriginalID:  originalID,
				DOI:         cloned.DOI,
				WorkJSON:    raw,
				PayloadHash: hash,
				CreatedAt:   now,
			}
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rec)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				continue
			}
			accepted++
			key := researchWorkKey(cloned)
			var existing researchWorkItem
			findErr := tx.Where("run_id = ? AND work_key = ?", runID, key).First(&existing).Error
			if errors.Is(findErr, gorm.ErrRecordNotFound) {
				item := researchWorkItem{
					ID:          runID + ":" + key,
					RunID:       runID,
					WorkKey:     key,
					DOI:         cloned.DOI,
					Title:       cloned.Title,
					Year:        cloned.Year,
					Citations:   cloned.CitationCount,
					SortKey:     researchSortKey(cloned),
					WorkJSON:    raw,
					SourceCount: 1,
					UpdatedAt:   now,
				}
				if err := tx.Create(&item).Error; err != nil {
					return err
				}
				uniqueDelta++
				continue
			}
			if findErr != nil {
				return findErr
			}
			var current domain.Work
			if err := json.Unmarshal(existing.WorkJSON, &current); err != nil {
				return err
			}
			merged := domain.MergeWork(current, cloned)
			mergedRaw, merr := json.Marshal(merged)
			if merr != nil {
				return merr
			}
			updates := map[string]any{
				"doi":          merged.DOI,
				"title":        merged.Title,
				"year":         merged.Year,
				"citations":    merged.CitationCount,
				"sort_key":     researchSortKey(merged),
				"work_json":    mergedRaw,
				"source_count": existing.SourceCount + 1,
				"updated_at":   now,
			}
			if err := tx.Model(&researchWorkItem{}).Where("id = ?", existing.ID).Updates(updates).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return accepted, uniqueDelta, mapStoreErr(err, "ingest research works")
}

// ListResearchWorks returns persisted unique works ordered by the requested sort.
func (s *Store) ListResearchWorks(ctx context.Context, runID, sortMode string, offset, limit int) ([]domain.Work, int, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 25
	}
	if offset < 0 {
		offset = 0
	}
	order := "sort_key ASC"
	switch sortMode {
	case "year":
		order = "year DESC, title ASC, work_key ASC"
	case "citations":
		order = "citations DESC, title ASC, work_key ASC"
	}
	var total int64
	if err := s.db.WithContext(ctx).Model(&researchWorkItem{}).Where("run_id = ?", runID).Count(&total).Error; err != nil {
		return nil, 0, mapStoreErr(err, "count research works")
	}
	var items []researchWorkItem
	if err := s.db.WithContext(ctx).Where("run_id = ?", runID).Order(order).Offset(offset).Limit(limit).Find(&items).Error; err != nil {
		return nil, 0, mapStoreErr(err, "list research works")
	}
	out := make([]domain.Work, 0, len(items))
	for _, item := range items {
		var work domain.Work
		if err := json.Unmarshal(item.WorkJSON, &work); err != nil {
			return nil, 0, mapStoreErr(err, "decode research work")
		}
		out = append(out, work)
	}
	return out, int(total), nil
}

func researchWorkKey(w domain.Work) string {
	if doi, ok := domain.NormalizeDOI(w.DOI); ok {
		return "doi:" + doi
	}
	for _, p := range []domain.Provider{domain.ProviderWOS, domain.ProviderScienceDirect, domain.ProviderSpringer, domain.ProviderIEEE, domain.ProviderOpenAlex, domain.ProviderArXiv} {
		if id := strings.TrimSpace(w.ExternalIDs[p]); id != "" {
			return string(p) + ":" + id
		}
	}
	sum := sha256.Sum256([]byte(strings.ToLower(w.Title) + "|" + strings.TrimSpace(w.ID)))
	return "title:" + hex.EncodeToString(sum[:8])
}

func researchSortKey(w domain.Work) string {
	title := strings.ToLower(strings.TrimSpace(w.Title))
	id := w.DOI
	if id == "" {
		id = w.ID
	}
	return title + "\x00" + id
}

func researchRunFromDomain(run ResearchRun) researchRunItem {
	return researchRunItem{
		ID:             run.ID,
		IdempotencyKey: run.IdempotencyKey,
		RequestJSON:    append([]byte(nil), run.RequestJSON...),
		RequestHash:    run.RequestHash,
		PlannerVersion: run.PlannerVersion,
		State:          run.State,
		Sort:           run.Sort,
		Scanned:        run.Scanned,
		Accepted:       run.Accepted,
		UniqueWorks:    run.UniqueWorks,
		MaxRecords:     run.MaxRecords,
		ExpiresAt:      run.ExpiresAt.UTC().UnixNano(),
		CreatedAt:      run.CreatedAt.UTC().UnixNano(),
		UpdatedAt:      run.UpdatedAt.UTC().UnixNano(),
		LastError:      run.LastError,
	}
}

func researchRunToDomain(item researchRunItem) ResearchRun {
	return ResearchRun{
		ID:             item.ID,
		IdempotencyKey: item.IdempotencyKey,
		RequestJSON:    append([]byte(nil), item.RequestJSON...),
		RequestHash:    item.RequestHash,
		PlannerVersion: item.PlannerVersion,
		State:          item.State,
		Sort:           item.Sort,
		Scanned:        item.Scanned,
		Accepted:       item.Accepted,
		UniqueWorks:    item.UniqueWorks,
		MaxRecords:     item.MaxRecords,
		ExpiresAt:      time.Unix(0, item.ExpiresAt).UTC(),
		CreatedAt:      time.Unix(0, item.CreatedAt).UTC(),
		UpdatedAt:      time.Unix(0, item.UpdatedAt).UTC(),
		LastError:      item.LastError,
	}
}

func researchJobFromDomain(job ResearchJob) researchJobItem {
	return researchJobItem{
		ID:           job.ID,
		RunID:        job.RunID,
		Provider:     string(job.Provider),
		QueryVariant: job.QueryVariant,
		PartitionKey: job.PartitionKey,
		VenueISSNs:   append([]string(nil), job.VenueISSNs...),
		FromYear:     job.FromYear,
		ToYear:       job.ToYear,
		InputCursor:  job.InputCursor,
		NextCursor:   job.NextCursor,
		State:        job.State,
		Scanned:      job.Scanned,
		Accepted:     job.Accepted,
		Total:        job.Total,
		RetryCount:   job.RetryCount,
		LastError:    job.LastError,
		UpdatedAt:    job.UpdatedAt.UTC().UnixNano(),
	}
}

func researchJobToDomain(item researchJobItem) ResearchJob {
	return ResearchJob{
		ID:           item.ID,
		RunID:        item.RunID,
		Provider:     domain.Provider(item.Provider),
		QueryVariant: item.QueryVariant,
		PartitionKey: item.PartitionKey,
		VenueISSNs:   append([]string(nil), item.VenueISSNs...),
		FromYear:     item.FromYear,
		ToYear:       item.ToYear,
		InputCursor:  item.InputCursor,
		NextCursor:   item.NextCursor,
		State:        item.State,
		Scanned:      item.Scanned,
		Accepted:     item.Accepted,
		Total:        item.Total,
		RetryCount:   item.RetryCount,
		LastError:    item.LastError,
		UpdatedAt:    time.Unix(0, item.UpdatedAt).UTC(),
	}
}
