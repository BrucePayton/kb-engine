package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DataSourceRepository provides data access for data sources
type DataSourceRepository struct {
	db *gorm.DB
}

// NewDataSourceRepository creates a new data source repository
func NewDataSourceRepository(db *gorm.DB) interfaces.DataSourceRepository {
	return &DataSourceRepository{db: db}
}

// Create inserts a new data source record
func (r *DataSourceRepository) Create(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	// GORM treats false as the zero value of bool. For a field tagged
	// default:true it replaces both the INSERT value and the in-memory field
	// with true, so a caller-selected false would be lost. Capture it, force
	// the column write, then restore the struct so Create's return value (and
	// the HTTP 201 body) match the database.
	syncDeletions := ds.SyncDeletions
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ds).Error; err != nil {
			return err
		}
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumn("sync_deletions", syncDeletions).Error
	})
	ds.SyncDeletions = syncDeletions
	return err
}

// FindByID retrieves a data source by ID
func (r *DataSourceRepository) FindByID(ctx context.Context, id string) (*types.DataSource, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var ds types.DataSource
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Where("deleted_at IS NULL").
		First(&ds).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrDataSourceNotFound
		}
		return nil, err
	}
	return &ds, nil
}

// FindByKnowledgeBase lists all data sources for a knowledge base
func (r *DataSourceRepository) FindByKnowledgeBase(ctx context.Context, kbID string) ([]*types.DataSource, error) {
	if kbID == "" {
		return nil, errors.New("knowledge base id is empty")
	}
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("knowledge_base_id = ?", kbID).
		Where("deleted_at IS NULL").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// Update updates an existing data source
func (r *DataSourceRepository) Update(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(ds).Updates(ds).Error; err != nil {
			return err
		}
		// GORM Updates(struct) deliberately skips zero values, which would make
		// a user-selected sync_deletions=false or manual-only schedule impossible to persist.
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumns(map[string]interface{}{
				"sync_deletions": ds.SyncDeletions,
				"sync_schedule":  ds.SyncSchedule,
			}).Error
	})
}

// UpdateStatus changes only the lifecycle status. Pause and resume use this
// instead of Update: a full-row write from the caller's snapshot would roll
// back last_sync_cursor, last_sync_at, last_sync_result or error_message that
// an in-flight sync persisted after the snapshot was read.
func (r *DataSourceRepository) UpdateStatus(ctx context.Context, id, status string) error {
	if id == "" {
		return errors.New("data source id is empty")
	}
	return r.db.WithContext(ctx).
		Model(&types.DataSource{}).
		Where("id = ?", id).
		UpdateColumns(map[string]interface{}{
			"status":     status,
			"updated_at": time.Now(),
		}).Error
}

// UpdateSyncState updates only fields managed by sync execution. GORM's
// Updates(struct) skips zero values, so use a map here to persist cleared error
// messages without broadening the generic Update method.
func (r *DataSourceRepository) UpdateSyncState(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	// Only an explicit pause or resume may cross the paused boundary.
	// Evaluate against the stored status in the update itself, so a worker's
	// snapshot cannot undo a pause or resume that happened during fetching.
	status := gorm.Expr("CASE WHEN status = ? OR ? = ? THEN status ELSE ? END",
		types.DataSourceStatusPaused, ds.Status, types.DataSourceStatusPaused, ds.Status)
	if err := r.db.WithContext(ctx).
		Model(&types.DataSource{}).
		Where("id = ?", ds.ID).
		Updates(map[string]interface{}{
			"status":           status,
			"last_sync_at":     ds.LastSyncAt,
			"last_sync_cursor": ds.LastSyncCursor,
			"last_sync_result": ds.LastSyncResult,
			"error_message":    ds.ErrorMessage,
			"updated_at":       time.Now().UTC(),
		}).Error; err != nil {
		return err
	}
	return nil
}

// Delete performs a soft delete
func (r *DataSourceRepository) Delete(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("id is empty")
	}
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Delete(&types.DataSource{}).Error; err != nil {
		return err
	}
	return nil
}

// FindActive retrieves all active data sources (used for scheduling)
func (r *DataSourceRepository) FindActive(ctx context.Context) ([]*types.DataSource, error) {
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("status = ?", types.DataSourceStatusActive).
		Where("deleted_at IS NULL").
		Where("sync_schedule != ''").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// SyncLogRepository provides data access for sync logs
type SyncLogRepository struct {
	db *gorm.DB
}

var _ interfaces.AsyncParseSyncLogRepository = (*SyncLogRepository)(nil)

// NewSyncLogRepository creates a new sync log repository
func NewSyncLogRepository(db *gorm.DB) interfaces.SyncLogRepository {
	return &SyncLogRepository{db: db}
}

// Create inserts a new sync log entry
func (r *SyncLogRepository) Create(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if err := r.db.WithContext(ctx).Create(log).Error; err != nil {
		return err
	}
	return nil
}

// CreateIfIdle serializes admissions against the source, including simultaneous manual and scheduled triggers.
func (r *SyncLogRepository) CreateIfIdle(ctx context.Context, entry *types.SyncLog) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ds types.DataSource
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ? AND tenant_id = ?", entry.DataSourceID, entry.TenantID).First(&ds).Error; err != nil {
			return err
		}
		active, err := (&SyncLogRepository{db: tx}).HasRunningSync(ctx, entry.DataSourceID)
		if err != nil {
			return err
		}
		if active {
			return types.ErrSyncAlreadyRunning
		}
		return tx.Create(entry).Error
	})
}

// FindByID retrieves a sync log by ID
func (r *SyncLogRepository) FindByID(ctx context.Context, id string) (*types.SyncLog, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrSyncLogNotFound
		}
		return nil, err
	}
	return &log, nil
}

// FindByDataSource lists sync logs for a data source with pagination
func (r *SyncLogRepository) FindByDataSource(ctx context.Context, dsID string, limit int, offset int) ([]*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	var logs []*types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Order("started_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&logs).Error; err != nil {
		return nil, err
	}
	return logs, nil
}

// FindLatest retrieves the most recent sync log for a data source
func (r *SyncLogRepository) FindLatest(ctx context.Context, dsID string) (*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Order("started_at DESC").
		Limit(1).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &log, nil
}

// HasRunningSync checks if a data source has any sync currently in "running" status.
func (r *SyncLogRepository) HasRunningSync(ctx context.Context, dsID string) (bool, error) {
	if dsID == "" {
		return false, errors.New("data source id is empty")
	}
	var count int64
	if err := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status = ?", types.SyncLogStatusRunning).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// Update updates an existing sync log entry
func (r *SyncLogRepository) Update(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if log.ID == "" {
		return errors.New("sync log id is empty")
	}
	if err := r.db.WithContext(ctx).
		Model(log).
		Updates(log).Error; err != nil {
		return err
	}
	return nil
}

// UpdateResult updates only fields produced by sync execution. Use an explicit
// map so empty error messages are written when a later sync succeeds.
func (r *SyncLogRepository) UpdateResult(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if log.ID == "" {
		return errors.New("sync log id is empty")
	}
	if err := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("id = ?", log.ID).
		Updates(map[string]interface{}{
			"status":        log.Status,
			"finished_at":   log.FinishedAt,
			"items_total":   log.ItemsTotal,
			"items_created": log.ItemsCreated,
			"items_updated": log.ItemsUpdated,
			"items_deleted": log.ItemsDeleted,
			"items_skipped": log.ItemsSkipped,
			"items_failed":  log.ItemsFailed,
			"error_message": log.ErrorMessage,
			"result":        log.Result,
			"updated_at":    time.Now().UTC(),
		}).Error; err != nil {
		return err
	}
	return nil
}

// CancelPendingByDataSource marks all non-terminal sync logs for a data source as canceled.
func (r *SyncLogRepository) CancelPendingByDataSource(ctx context.Context, dsID string) error {
	if dsID == "" {
		return errors.New("data source id is empty")
	}
	now := time.Now().UTC()
	return r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status IN ?", []string{types.SyncLogStatusRunning, "pending"}).
		Updates(map[string]interface{}{
			"status":        types.SyncLogStatusCanceled,
			"finished_at":   &now,
			"error_message": "data source deleted",
		}).Error
}

// CleanupOldLogs applies each source's retention policy, including soft-deleted
// sources. Missing sources and non-positive policies use the default (normally
// 30 days). Failed logs of live sources may still be retried by Asynq.
func (r *SyncLogRepository) CleanupOldLogs(ctx context.Context, defaultRetentionDays int) error {
	if defaultRetentionDays <= 0 {
		defaultRetentionDays = 30
	}
	var periods []int
	if err := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
		Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", defaultRetentionDays).
		Distinct().Pluck("sync_log_retention_days", &periods).Error; err != nil {
		return err
	}
	periods = append(periods, defaultRetentionDays)
	now := time.Now().UTC()
	sourceByID := "data_sources.id = sync_logs.data_source_id"
	sourceMatch := sourceByID + " AND data_sources.tenant_id = sync_logs.tenant_id"
	liveSource := r.db.WithContext(ctx).Model(&types.DataSource{}).Select("1").Where(sourceByID)
	terminal := r.db.WithContext(ctx).
		Where("status IN ?", []string{
			types.SyncLogStatusSuccess, types.SyncLogStatusPartial, types.SyncLogStatusCanceled,
		}).
		Or("status = ? AND NOT EXISTS (?)", types.SyncLogStatusFailed, liveSource)
	for _, days := range periods {
		// A very large user policy must not overflow a time.Duration and turn
		// into a recent cutoff. No valid log can predate year 1.
		if days > now.Year()*366 {
			continue
		}
		cutoff := now.AddDate(0, 0, -days)
		if cutoff.Year() < 1 {
			continue
		}
		sources := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
			Select("1")
		policy := "EXISTS (?)"
		if days == defaultRetentionDays {
			// Also retire orphan logs after the default horizon instead of
			// keeping them forever once their source has been removed.
			policy = "NOT EXISTS (?)"
			sources = sources.Where(sourceByID).
				Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", days)
		} else {
			sources = sources.Where(sourceMatch).
				Where("sync_log_retention_days = ?", days)
		}
		if err := r.db.WithContext(ctx).
			Where(terminal).
			Where("COALESCE(finished_at, started_at) < ?", cutoff).
			Where(policy, sources).
			Delete(&types.SyncLog{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func lockSyncLogForUpdate(tx *gorm.DB, syncLogID string) (*types.SyncLog, error) {
	var syncLog types.SyncLog
	q := tx.Where("id = ?", syncLogID)
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&syncLog).Error; err != nil {
		return nil, err
	}
	return &syncLog, nil
}

func parseSyncLogResultOrEmpty(syncLog *types.SyncLog) *types.SyncResult {
	if syncLog == nil || len(syncLog.Result) == 0 {
		return &types.SyncResult{}
	}
	res, err := syncLog.ParseResult()
	if err != nil || res == nil {
		return &types.SyncResult{}
	}
	return res
}

func convergeSyncLogTx(tx *gorm.DB, syncLog *types.SyncLog, res *types.SyncResult) error {
	var asyncFailed, asyncSucceeded, asyncEnqueued int
	var circuitBroken bool
	if res.AsyncParse != nil {
		asyncFailed = res.AsyncParse.Failed
		asyncSucceeded = res.AsyncParse.Succeeded
		asyncEnqueued = res.AsyncParse.Enqueued
		circuitBroken = res.AsyncParse.CircuitBroken
	}
	syncOnlySuccess := max(0, res.Created+res.Updated-asyncEnqueued) + res.Deleted + res.Skipped
	effectiveSucceeded := syncOnlySuccess + asyncSucceeded
	totalFailures := res.Failed

	var status, errMsg string
	switch {
	case totalFailures == 0 && res.DeletionFailed == 0 && asyncFailed == 0:
		status = types.SyncLogStatusSuccess
		errMsg = ""
	case circuitBroken:
		status = types.SyncLogStatusFailed
		errMsg = fmt.Sprintf(
			"consecutive async parse failure limit (%d) reached; %d document(s) failed to sync",
			types.MaxConsecutiveAsyncParseFailures, totalFailures,
		)
	case effectiveSucceeded == 0 && totalFailures > 0:
		status = types.SyncLogStatusFailed
		errMsg = fmt.Sprintf("%d document(s) failed to sync", totalFailures)
	default:
		status = types.SyncLogStatusPartial
		errMsg = fmt.Sprintf("%d document(s) failed to sync", totalFailures)
		if res.DeletionFailed > 0 {
			errMsg += fmt.Sprintf("; %d deletion failure(s) will only retry on the next full sync", res.DeletionFailed)
		}
	}

	if res.AsyncParse != nil {
		res.AsyncParse.CompletedTasks = nil
	}
	now := time.Now().UTC()
	resultJSON, err := res.ToJSON()
	if err != nil {
		return err
	}

	syncLog.Status = status
	syncLog.FinishedAt = &now
	syncLog.ItemsTotal = res.Total
	syncLog.ItemsCreated = res.Created
	syncLog.ItemsUpdated = res.Updated
	syncLog.ItemsDeleted = res.Deleted
	syncLog.ItemsSkipped = res.Skipped
	syncLog.ItemsFailed = totalFailures
	syncLog.ErrorMessage = errMsg
	syncLog.Result = resultJSON

	if err := tx.Model(&types.SyncLog{}).
		Where("id = ?", syncLog.ID).
		Updates(map[string]interface{}{
			"status":        syncLog.Status,
			"finished_at":   syncLog.FinishedAt,
			"items_total":   syncLog.ItemsTotal,
			"items_created": syncLog.ItemsCreated,
			"items_updated": syncLog.ItemsUpdated,
			"items_deleted": syncLog.ItemsDeleted,
			"items_skipped": syncLog.ItemsSkipped,
			"items_failed":  syncLog.ItemsFailed,
			"error_message": syncLog.ErrorMessage,
			"result":        syncLog.Result,
			"updated_at":    now,
		}).Error; err != nil {
		return err
	}

	if tx.Migrator().HasTable(&types.DataSource{}) && syncLog.DataSourceID != "" {
		dsStatus := gorm.Expr("CASE WHEN status = ? THEN status ELSE ? END",
			types.DataSourceStatusPaused, types.DataSourceStatusActive)
		if status == types.SyncLogStatusFailed {
			dsStatus = gorm.Expr("CASE WHEN status = ? THEN status ELSE ? END",
				types.DataSourceStatusPaused, types.DataSourceStatusError)
		}
		if err := tx.Model(&types.DataSource{}).
			Where("id = ?", syncLog.DataSourceID).
			Updates(map[string]interface{}{
				"status":           dsStatus,
				"last_sync_result": resultJSON,
				"error_message":    errMsg,
				"updated_at":       now,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

// RecordAsyncParseOutcome atomically records one terminal async parse outcome
// for syncLogID and converges SyncLog.Status once all enqueued parses drain.
func (r *SyncLogRepository) RecordAsyncParseOutcome(
	ctx context.Context, syncLogID string, succeeded bool, itemErr *types.SyncItemError, taskKey ...string,
) error {
	if syncLogID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		syncLog, err := lockSyncLogForUpdate(tx, syncLogID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if syncLog.Status != types.SyncLogStatusRunning {
			return nil
		}

		res := parseSyncLogResultOrEmpty(syncLog)
		if res.AsyncParse == nil {
			res.AsyncParse = &types.AsyncParseSummary{}
		}
		if len(taskKey) > 0 && taskKey[0] != "" {
			if res.AsyncParse.CompletedTasks == nil {
				res.AsyncParse.CompletedTasks = map[string]bool{}
			}
			if _, exists := res.AsyncParse.CompletedTasks[taskKey[0]]; exists {
				return nil
			}
			res.AsyncParse.CompletedTasks[taskKey[0]] = succeeded
		}
		if succeeded {
			res.AsyncParse.Succeeded++
			res.AsyncParse.ConsecutiveFailed = 0
		} else {
			res.AsyncParse.Failed++
			res.AsyncParse.ConsecutiveFailed++
			if res.AsyncParse.ConsecutiveFailed >= types.MaxConsecutiveAsyncParseFailures {
				res.AsyncParse.CircuitBroken = true
			}
			res.Failed++
			if itemErr != nil && len(res.Errors) < 100 {
				res.Errors = append(res.Errors, *itemErr)
			}
		}

		if res.AsyncParse.EnumerationDone {
			completed := res.AsyncParse.Succeeded + res.AsyncParse.Failed
			res.AsyncParse.Pending = max(0, res.AsyncParse.Enqueued-completed)
			if res.AsyncParse.Pending == 0 {
				return convergeSyncLogTx(tx, syncLog, res)
			}
		}

		resultJSON, err := res.ToJSON()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		return tx.Model(&types.SyncLog{}).
			Where("id = ?", syncLog.ID).
			Updates(map[string]interface{}{
				"items_failed": res.Failed,
				"result":       resultJSON,
				"updated_at":   now,
			}).Error
	})
}

// FinalizeIfDrained transitions a running SyncLog to its terminal state once
// enumeration has completed and all async parse tasks have finished.
func (r *SyncLogRepository) FinalizeIfDrained(ctx context.Context, syncLogID string) error {
	if syncLogID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		syncLog, err := lockSyncLogForUpdate(tx, syncLogID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if syncLog.Status != types.SyncLogStatusRunning {
			return nil
		}
		res := parseSyncLogResultOrEmpty(syncLog)
		if res.AsyncParse == nil || !res.AsyncParse.EnumerationDone {
			return nil
		}
		completed := res.AsyncParse.Succeeded + res.AsyncParse.Failed
		res.AsyncParse.Pending = max(0, res.AsyncParse.Enqueued-completed)
		if res.AsyncParse.Pending > 0 {
			return nil
		}
		return convergeSyncLogTx(tx, syncLog, res)
	})
}

// FinalizeAsyncEnumeration records the enumeration totals and expected async
// parse count, keeping the SyncLog in "running" until all async tasks drain.
// Any worker outcomes that finished before enumeration completed are merged.
func (r *SyncLogRepository) FinalizeAsyncEnumeration(
	ctx context.Context, syncLogID string, enumResult *types.SyncResult, asyncEnqueued int,
) (*types.SyncLog, error) {
	if syncLogID == "" {
		return nil, errors.New("sync log id is empty")
	}
	var updated *types.SyncLog
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		syncLog, err := lockSyncLogForUpdate(tx, syncLogID)
		if err != nil {
			return err
		}
		existingRes := parseSyncLogResultOrEmpty(syncLog)
		if syncLog.Status != types.SyncLogStatusRunning || existingRes.AsyncParse != nil && existingRes.AsyncParse.EnumerationDone {
			updated = syncLog
			return nil
		}

		var merged types.SyncResult
		if enumResult != nil {
			merged = *enumResult
			merged.Errors = append([]types.SyncItemError(nil), enumResult.Errors...)
			merged.DeletedItems = append([]types.SyncDeletedItem(nil), enumResult.DeletedItems...)
		}
		merged.Failed += existingRes.Failed
		for _, e := range existingRes.Errors {
			if len(merged.Errors) >= 100 {
				break
			}
			merged.Errors = append(merged.Errors, e)
		}

		ap := &types.AsyncParseSummary{}
		if existingRes.AsyncParse != nil {
			*ap = *existingRes.AsyncParse
		}
		ap.Enqueued = asyncEnqueued
		ap.EnumerationDone = true
		completed := ap.Succeeded + ap.Failed
		ap.Pending = max(0, asyncEnqueued-completed)
		merged.AsyncParse = ap

		if ap.Pending == 0 {
			if err := convergeSyncLogTx(tx, syncLog, &merged); err != nil {
				return err
			}
			updated = syncLog
			return nil
		}

		resultJSON, err := json.Marshal(&merged)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		syncLog.Status = types.SyncLogStatusRunning
		syncLog.FinishedAt = nil
		syncLog.ItemsTotal = merged.Total
		syncLog.ItemsCreated = merged.Created
		syncLog.ItemsUpdated = merged.Updated
		syncLog.ItemsDeleted = merged.Deleted
		syncLog.ItemsSkipped = merged.Skipped
		syncLog.ItemsFailed = merged.Failed
		syncLog.ErrorMessage = ""
		syncLog.Result = types.JSON(resultJSON)

		if err := tx.Model(&types.SyncLog{}).
			Where("id = ?", syncLog.ID).
			Updates(map[string]interface{}{
				"status":        syncLog.Status,
				"finished_at":   nil,
				"items_total":   syncLog.ItemsTotal,
				"items_created": syncLog.ItemsCreated,
				"items_updated": syncLog.ItemsUpdated,
				"items_deleted": syncLog.ItemsDeleted,
				"items_skipped": syncLog.ItemsSkipped,
				"items_failed":  syncLog.ItemsFailed,
				"error_message": "",
				"result":        syncLog.Result,
				"updated_at":    now,
			}).Error; err != nil {
			return err
		}
		if tx.Migrator().HasTable(&types.DataSource{}) && syncLog.DataSourceID != "" {
			if err := tx.Model(&types.DataSource{}).
				Where("id = ?", syncLog.DataSourceID).
				Updates(map[string]interface{}{
					"last_sync_result": syncLog.Result,
					"updated_at":       now,
				}).Error; err != nil {
				return err
			}
		}
		updated = syncLog
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// ReconcileOrphanedRunningSyncLog converges a SyncLog left in "running" state
// after all of its live queue tasks have exited (for example, when a transient
// database outage prevented dead-letter callbacks from recording terminal parse
// failures). Returns (true, nil) when the row transitioned to a terminal state.
func (r *SyncLogRepository) ReconcileOrphanedRunningSyncLog(
	ctx context.Context, syncLogID string, cutoff time.Time, reason string,
) (bool, error) {
	if syncLogID == "" {
		return false, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "no live sync or async parse tasks remain in queue (reconciled by housekeeping)"
	}
	var transitioned bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		syncLog, err := lockSyncLogForUpdate(tx, syncLogID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if syncLog.Status != types.SyncLogStatusRunning {
			return nil
		}
		lastTouch := syncLog.UpdatedAt
		if lastTouch.IsZero() {
			lastTouch = syncLog.StartedAt
		}
		if lastTouch.After(cutoff) {
			return nil
		}

		res := parseSyncLogResultOrEmpty(syncLog)
		if res.AsyncParse != nil && res.AsyncParse.EnumerationDone {
			completed := res.AsyncParse.Succeeded + res.AsyncParse.Failed
			missing := max(0, res.AsyncParse.Enqueued-completed)
			if missing > 0 {
				res.AsyncParse.Failed += missing
				res.Failed += missing
				if len(res.Errors) < 100 {
					res.Errors = append(res.Errors, types.SyncItemError{
						Code:    "parse_reconciled",
						Title:   "async_parse_reconcile",
						Message: fmt.Sprintf("%d async document parse task(s) exited queue without reporting outcome: %s", missing, reason),
					})
				}
			}
			res.AsyncParse.Pending = 0
			if err := convergeSyncLogTx(tx, syncLog, res); err != nil {
				return err
			}
			transitioned = true
			return nil
		}

		// Enumeration itself never finished and no live sync task remains.
		if res.AsyncParse != nil {
			res.AsyncParse.CompletedTasks = nil
			res.AsyncParse.Pending = 0
		}
		now := time.Now().UTC()
		resultJSON, err := res.ToJSON()
		if err != nil {
			return err
		}
		if err := tx.Model(&types.SyncLog{}).
			Where("id = ?", syncLog.ID).
			Updates(map[string]interface{}{
				"status":        types.SyncLogStatusFailed,
				"finished_at":   &now,
				"error_message": reason,
				"result":        resultJSON,
				"updated_at":    now,
			}).Error; err != nil {
			return err
		}
		if tx.Migrator().HasTable(&types.DataSource{}) && syncLog.DataSourceID != "" {
			dsStatus := gorm.Expr("CASE WHEN status = ? THEN status ELSE ? END",
				types.DataSourceStatusPaused, types.DataSourceStatusError)
			if err := tx.Model(&types.DataSource{}).
				Where("id = ?", syncLog.DataSourceID).
				Updates(map[string]interface{}{
					"status":           dsStatus,
					"last_sync_result": resultJSON,
					"error_message":    reason,
					"updated_at":       now,
				}).Error; err != nil {
				return err
			}
		}
		transitioned = true
		return nil
	})
	return transitioned, err
}

// PatchSyncSettings never writes runtime state or fields omitted by the request.
func (r *DataSourceRepository) PatchSyncSettings(
	ctx context.Context, ds *types.DataSource, expectedConfig types.JSON, fields []string,
) error {
	if ds == nil || ds.ID == "" || ds.TenantID == 0 || len(fields) == 0 {
		return errors.New("data source identity and settings are required")
	}
	values := map[string]any{}
	query := r.db.WithContext(ctx).Model(&types.DataSource{}).
		Where("id = ? AND tenant_id = ?", ds.ID, ds.TenantID)
	for _, field := range fields {
		switch field {
		case "sync_schedule":
			values[field] = ds.SyncSchedule
		case "sync_mode":
			values[field] = ds.SyncMode
		case "conflict_strategy":
			values[field] = ds.ConflictStrategy
		case "sync_deletions":
			values[field] = ds.SyncDeletions
		case "config":
			values[field] = ds.Config
			// Config includes credentials and connector settings. Refuse to replace
			// them if another request changed them while selection was being edited.
			query = query.Where("config = ?", expectedConfig)
		default:
			return errors.New("unsupported sync setting")
		}
	}
	result := query.Updates(values)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return types.ErrDataSourceSettingsConflict
	}
	return nil
}
