package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const syncLogHousekeepingDDL = `
CREATE TABLE IF NOT EXISTS data_sources (
    id VARCHAR(64) PRIMARY KEY,
    tenant_id INTEGER NOT NULL DEFAULT 0,
    knowledge_base_id VARCHAR(64),
    name TEXT,
    type VARCHAR(50),
    config TEXT,
    sync_schedule TEXT,
    sync_mode VARCHAR(20) DEFAULT 'incremental',
    status VARCHAR(32) DEFAULT 'active',
    conflict_strategy VARCHAR(32) DEFAULT 'overwrite',
    sync_deletions BOOLEAN DEFAULT 1,
    last_sync_at DATETIME,
    last_sync_cursor TEXT,
    last_sync_result TEXT,
    error_message TEXT,
    sync_log_retention_days INTEGER DEFAULT 30,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    deleted_at DATETIME
);
CREATE TABLE IF NOT EXISTS sync_logs (
    id VARCHAR(64) PRIMARY KEY,
    data_source_id VARCHAR(64),
    tenant_id INTEGER NOT NULL DEFAULT 0,
    status VARCHAR(32),
    started_at DATETIME,
    finished_at DATETIME,
    items_total INTEGER DEFAULT 0,
    items_created INTEGER DEFAULT 0,
    items_updated INTEGER DEFAULT 0,
    items_deleted INTEGER DEFAULT 0,
    items_skipped INTEGER DEFAULT 0,
    items_failed INTEGER DEFAULT 0,
    error_message TEXT,
    result TEXT,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS task_dead_letters (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 0,
    task_type VARCHAR(64),
    scope VARCHAR(32),
    scope_id VARCHAR(64),
    related_id VARCHAR(64) DEFAULT '',
    payload BLOB,
    last_error TEXT,
    fail_count INTEGER DEFAULT 1,
    failed_at DATETIME,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
`

type syncLogAwareFakeInspector struct {
	fakeTaskInspector
	syncLogIDs map[string]struct{}
	supported  bool
	syncErr    error
	onProbe    func()
}

func (f *syncLogAwareFakeInspector) QueuedSyncLogIDs(context.Context) (map[string]struct{}, bool, error) {
	if f.onProbe != nil {
		f.onProbe()
	}
	if f.syncErr != nil {
		return nil, f.supported, f.syncErr
	}
	return f.syncLogIDs, f.supported, nil
}

func TestHousekeepingSweepE_PreservesProgressCommittedDuringQueueProbe(t *testing.T) {
	ctx := context.Background()
	db := newSyncLogHousekeepingTestDB(t)
	now := time.Now().UTC()
	result, err := (&types.SyncResult{
		Created: 2,
		AsyncParse: &types.AsyncParseSummary{
			Enqueued: 2, Pending: 2, EnumerationDone: true,
		},
	}).ToJSON()
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.SyncLog{
		ID: "sync-progress", TenantID: 1, Status: types.SyncLogStatusRunning,
		StartedAt: now.Add(-30 * time.Minute), UpdatedAt: now.Add(-5 * time.Minute), Result: result,
	}).Error)
	repo := apprepo.NewSyncLogRepository(db).(interfaces.AsyncParseSyncLogRepository)
	inspector := &syncLogAwareFakeInspector{
		supported: true,
		onProbe: func() {
			require.NoError(t, repo.RecordAsyncParseOutcome(ctx, "sync-progress", true, nil, "doc:1"))
		},
	}
	NewHousekeepingService(db, nil, inspector, nil).runSweep(ctx)

	var log types.SyncLog
	require.NoError(t, db.First(&log, "id = ?", "sync-progress").Error)
	require.Equal(t, types.SyncLogStatusRunning, log.Status)
	parsed, err := log.ParseResult()
	require.NoError(t, err)
	require.NotNil(t, parsed.AsyncParse)
	assert.Equal(t, 1, parsed.AsyncParse.Succeeded)
	assert.Equal(t, 1, parsed.AsyncParse.Pending)
}

func TestHousekeepingSweepE_ProtectsNewerAndOutOfScopeKnowledge(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	deadAt := now.Add(-5 * time.Minute)
	for _, tc := range []struct {
		name         string
		rowTenant    uint64
		rowKB        string
		rowUpdatedAt time.Time
		logTenant    uint64
		newerAttempt bool
	}{
		{"newer-row-progress", 1, "kb-1", now, 1, false},
		{"newer-parse-attempt", 1, "kb-1", deadAt.Add(-time.Minute), 1, true},
		{"foreign-knowledge-tenant", 2, "kb-1", deadAt.Add(-time.Minute), 1, false},
		{"foreign-knowledge-base", 1, "kb-2", deadAt.Add(-time.Minute), 1, false},
		{"foreign-sync-log-tenant", 1, "kb-1", deadAt.Add(-time.Minute), 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newSyncLogHousekeepingTestDB(t)
			require.NoError(t, db.Exec(
				"INSERT INTO knowledges (id, tenant_id, knowledge_base_id, parse_status, updated_at) VALUES (?, ?, ?, ?, ?)",
				"doc", tc.rowTenant, tc.rowKB, types.ParseStatusProcessing, tc.rowUpdatedAt,
			).Error)
			if tc.newerAttempt {
				require.NoError(t, db.Exec(
					"INSERT INTO knowledge_processing_spans (knowledge_id, attempt, span_id, name, kind, status) VALUES (?, ?, ?, ?, ?, ?)",
					"doc", 2, "root-new", "process", "root", types.SpanStatusRunning,
				).Error)
			}
			result, err := (&types.SyncResult{
				Created: 2,
				AsyncParse: &types.AsyncParseSummary{
					Enqueued: 2, Pending: 2, EnumerationDone: true,
				},
			}).ToJSON()
			require.NoError(t, err)
			log := types.SyncLog{
				ID: "sync-1", TenantID: tc.logTenant, Status: types.SyncLogStatusRunning,
				StartedAt: deadAt.Add(-10 * time.Minute), Result: result,
			}
			require.NoError(t, db.Create(&log).Error)
			payload, err := json.Marshal(types.DocumentProcessPayload{
				KnowledgeID: "doc", TenantID: 1, KnowledgeBaseID: "kb-1",
				SyncLogID: log.ID, Attempt: 1,
			})
			require.NoError(t, err)
			require.NoError(t, db.Create(&types.TaskDeadLetter{
				TenantID: 1, TaskType: types.TypeDataSourceDocumentProcess,
				Scope: types.TaskScopeKnowledge, ScopeID: "doc", Payload: payload, FailedAt: deadAt,
			}).Error)

			repo := apprepo.NewSyncLogRepository(db).(interfaces.AsyncParseSyncLogRepository)
			service := NewHousekeepingService(db, nil, nil, nil)
			service.harvestDeadLetterSyncOutcomes(ctx, []types.SyncLog{log}, repo)
			service.harvestDeadLetterSyncOutcomes(ctx, []types.SyncLog{log}, repo)

			var row types.Knowledge
			require.NoError(t, db.First(&row, "id = ?", "doc").Error)
			assert.Equal(t, types.ParseStatusProcessing, row.ParseStatus)
			require.NoError(t, db.First(&log, "id = ?", log.ID).Error)
			parsed, err := log.ParseResult()
			require.NoError(t, err)
			require.NotNil(t, parsed.AsyncParse)
			if tc.logTenant == 1 {
				assert.Equal(t, 1, parsed.AsyncParse.Failed)
			} else {
				assert.Zero(t, parsed.AsyncParse.Failed)
			}
		})
	}
}

func newSyncLogHousekeepingTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(knowledgeTestDDL).Error)
	require.NoError(t, db.Exec(housekeepingSpansDDL).Error)
	require.NoError(t, db.Exec(syncLogHousekeepingDDL).Error)
	return db
}

func TestHousekeepingSweepE_HarvestsDeadLettersAndConvergesSyncLog(t *testing.T) {
	ctx := context.Background()
	db := newSyncLogHousekeepingTestDB(t)
	now := time.Now().UTC()
	startedAt := now.Add(-15 * time.Minute)

	require.NoError(t, db.Create(&types.DataSource{
		ID: "ds-1", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Feishu", Type: "feishu", Status: types.DataSourceStatusActive,
	}).Error)
	require.NoError(t, db.Exec(
		`INSERT INTO knowledges (id, tenant_id, knowledge_base_id, title, parse_status, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"k-failed", 1, "kb-1", "broken.doc", types.ParseStatusProcessing, now.Add(-10*time.Minute),
	).Error)

	// 2 docs enqueued, 1 succeeded, 1 pending whose dead-letter callback missed RecordAsyncParseOutcome.
	resJSON, err := (&types.SyncResult{
		Total:   2,
		Created: 2,
		AsyncParse: &types.AsyncParseSummary{
			Enqueued:        2,
			Succeeded:       1,
			Failed:          0,
			Pending:         1,
			EnumerationDone: true,
			CompletedTasks:  map[string]bool{"k-ok:0": true},
		},
	}).ToJSON()
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.SyncLog{
		ID:           "sync-1",
		DataSourceID: "ds-1",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    startedAt,
		ItemsTotal:   2,
		ItemsCreated: 2,
		Result:       resJSON,
		UpdatedAt:    now.Add(-5 * time.Minute),
	}).Error)

	payloadBytes, err := json.Marshal(types.DocumentProcessPayload{
		KnowledgeID: "k-failed",
		TenantID:    1,
		FileName:    "broken.doc",
		SyncLogID:   "sync-1",
		Attempt:     0,
	})
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.TaskDeadLetter{
		TenantID:  1,
		TaskType:  types.TypeDataSourceDocumentProcess,
		Scope:     "knowledge",
		ScopeID:   "k-failed",
		Payload:   payloadBytes,
		LastError: "DSC HTTP status 502",
		FailCount: 4,
		FailedAt:  now.Add(-4 * time.Minute),
	}).Error)

	inspector := &syncLogAwareFakeInspector{syncLogIDs: map[string]struct{}{}, supported: true}
	hk := NewHousekeepingService(db, nil, inspector, nil)
	hk.runSweep(ctx)

	var updatedLog types.SyncLog
	require.NoError(t, db.Where("id = ?", "sync-1").First(&updatedLog).Error)
	assert.Equal(t, types.SyncLogStatusPartial, updatedLog.Status)
	assert.Equal(t, 1, updatedLog.ItemsFailed)
	assert.NotNil(t, updatedLog.FinishedAt)

	var updatedKnowledge types.Knowledge
	require.NoError(t, db.Where("id = ?", "k-failed").First(&updatedKnowledge).Error)
	assert.Equal(t, types.ParseStatusFailed, updatedKnowledge.ParseStatus)
	assert.Contains(t, updatedKnowledge.ErrorMessage, "502")

	// Future syncs are now unlocked (HasRunningSync == false).
	syncRepo := apprepo.NewSyncLogRepository(db).(interfaces.SyncLogRepository)
	running, err := syncRepo.HasRunningSync(ctx, "ds-1")
	require.NoError(t, err)
	assert.False(t, running)
}

func TestHousekeepingSweepE_ReconcilesOrphanedSyncLogWithoutDeadLetterRows(t *testing.T) {
	ctx := context.Background()
	db := newSyncLogHousekeepingTestDB(t)
	now := time.Now().UTC()

	require.NoError(t, db.Create(&types.DataSource{
		ID: "ds-2", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Feishu-640", Type: "feishu", Status: types.DataSourceStatusActive,
	}).Error)

	// Simulates transient DB outage where 59 tasks archived in Redis without
	// writing either task_dead_letters or RecordAsyncParseOutcome.
	resJSON, err := (&types.SyncResult{
		Total:   640,
		Created: 640,
		Failed:  8,
		AsyncParse: &types.AsyncParseSummary{
			Enqueued:        640,
			Succeeded:       573,
			Failed:          8,
			Pending:         59,
			EnumerationDone: true,
		},
	}).ToJSON()
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.SyncLog{
		ID:           "sync-orphaned",
		DataSourceID: "ds-2",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    now.Add(-30 * time.Minute),
		ItemsTotal:   640,
		ItemsCreated: 640,
		ItemsFailed:  8,
		Result:       resJSON,
		UpdatedAt:    now.Add(-5 * time.Minute),
	}).Error)

	// Also seed a live sync that STILL has queued tasks in Redis -> must NOT be touched.
	require.NoError(t, db.Create(&types.SyncLog{
		ID:           "sync-live",
		DataSourceID: "ds-live",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    now.Add(-30 * time.Minute),
		ItemsTotal:   10,
		Result:       resJSON,
		UpdatedAt:    now.Add(-5 * time.Minute),
	}).Error)

	// Also seed a sync whose enumeration died with no queue task -> must converge to failed.
	require.NoError(t, db.Create(&types.SyncLog{
		ID:           "sync-enum-dead",
		DataSourceID: "ds-3",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    now.Add(-20 * time.Minute),
		UpdatedAt:    now.Add(-5 * time.Minute),
	}).Error)

	inspector := &syncLogAwareFakeInspector{
		syncLogIDs: map[string]struct{}{"sync-live": {}},
		supported:  true,
	}
	hk := NewHousekeepingService(db, nil, inspector, nil)
	hk.runSweep(ctx)

	var orphaned types.SyncLog
	require.NoError(t, db.Where("id = ?", "sync-orphaned").First(&orphaned).Error)
	assert.Equal(t, types.SyncLogStatusPartial, orphaned.Status)
	assert.Equal(t, 67, orphaned.ItemsFailed) // 8 + 59 reconciled
	assert.NotNil(t, orphaned.FinishedAt)

	var parsed types.SyncResult
	require.NoError(t, json.Unmarshal(orphaned.Result, &parsed))
	require.NotNil(t, parsed.AsyncParse)
	assert.Equal(t, 0, parsed.AsyncParse.Pending)
	assert.Equal(t, 67, parsed.AsyncParse.Failed)
	assert.Equal(t, 573, parsed.AsyncParse.Succeeded)

	var live types.SyncLog
	require.NoError(t, db.Where("id = ?", "sync-live").First(&live).Error)
	assert.Equal(t, types.SyncLogStatusRunning, live.Status)

	var enumDead types.SyncLog
	require.NoError(t, db.Where("id = ?", "sync-enum-dead").First(&enumDead).Error)
	assert.Equal(t, types.SyncLogStatusFailed, enumDead.Status)
	assert.NotNil(t, enumDead.FinishedAt)
}

func TestHousekeepingSweepE_DefersOnRedisErrorAndRespectsLiteModeThreshold(t *testing.T) {
	ctx := context.Background()
	db := newSyncLogHousekeepingTestDB(t)
	now := time.Now().UTC()

	require.NoError(t, db.Create(&types.SyncLog{
		ID:           "sync-redis-err",
		DataSourceID: "ds-1",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    now.Add(-20 * time.Minute),
		UpdatedAt:    now.Add(-10 * time.Minute),
	}).Error)

	// Redis failure must defer reconciliation (fail-safe).
	errInspector := &syncLogAwareFakeInspector{supported: true, syncErr: errors.New("redis down")}
	NewHousekeepingService(db, nil, errInspector, nil).runSweep(ctx)
	var row types.SyncLog
	require.NoError(t, db.Where("id = ?", "sync-redis-err").First(&row).Error)
	assert.Equal(t, types.SyncLogStatusRunning, row.Status)

	// Lite mode (supported=false) must NOT kill a 10-minute-old running sync (< 1h10m threshold).
	liteInspector := &syncLogAwareFakeInspector{supported: false}
	NewHousekeepingService(db, nil, liteInspector, nil).runSweep(ctx)
	require.NoError(t, db.Where("id = ?", "sync-redis-err").First(&row).Error)
	assert.Equal(t, types.SyncLogStatusRunning, row.Status)
}
