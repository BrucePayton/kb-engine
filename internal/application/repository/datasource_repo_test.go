package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupDataSourceRepoTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}, &types.SyncLog{}))
	return db
}

func TestDataSourceRepositoryUpdateSyncStateClearsErrorMessage(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	now := time.Now().UTC()
	result := types.JSON(`{"total":0}`)

	ds := &types.DataSource{
		ID:              "ds-1",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		Status:          types.DataSourceStatusError,
		ErrorMessage:    "previous failure",
	}
	require.NoError(t, repo.Create(context.Background(), ds))

	ds.Status = types.DataSourceStatusActive
	ds.ErrorMessage = ""
	ds.LastSyncAt = &now
	ds.LastSyncResult = result
	require.NoError(t, repo.UpdateSyncState(context.Background(), ds))

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.Equal(t, types.DataSourceStatusActive, stored.Status)
	assert.Empty(t, stored.ErrorMessage)
	assert.Equal(t, result.ToString(), stored.LastSyncResult.ToString())
	require.NotNil(t, stored.LastSyncAt)
}

func TestDataSourceRepositoryUpdatePersistsDisabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-sync-deletions",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   true,
	}
	require.NoError(t, repo.Create(ctx, ds))

	ds.SyncDeletions = false
	require.NoError(t, repo.Update(ctx, ds))
	assert.False(t, ds.SyncDeletions)

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)

	ds.SyncDeletions = true
	require.NoError(t, repo.Update(ctx, ds))
	assert.True(t, ds.SyncDeletions)
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.True(t, stored.SyncDeletions)
}

func TestDataSourceRepositoryCreatePersistsDisabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-create-sync-deletions",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   false,
	}
	require.NoError(t, repo.Create(ctx, ds))
	assert.False(t, ds.SyncDeletions, "Create must not leave the in-memory field hydrated to the GORM default")

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)

	// A later Updates() on the same pointer must not persist the hydrated default.
	ds.Name = "Renamed"
	require.NoError(t, repo.Update(ctx, ds))
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.False(t, stored.SyncDeletions)
	assert.Equal(t, "Renamed", stored.Name)
}

func TestDataSourceRepositoryCreatePersistsEnabledSyncDeletions(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	ds := &types.DataSource{
		ID:              "ds-create-sync-deletions-enabled",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Feishu",
		Type:            types.ConnectorTypeFeishu,
		SyncDeletions:   true,
	}
	require.NoError(t, repo.Create(ctx, ds))
	assert.True(t, ds.SyncDeletions)

	var stored types.DataSource
	require.NoError(t, db.First(&stored, "id = ?", ds.ID).Error)
	assert.True(t, stored.SyncDeletions)
}

func TestDataSourceRepositoryDeleteSoftDeletesOnSQLite(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewDataSourceRepository(db)
	ctx := context.Background()

	target := &types.DataSource{
		ID:              "ds-delete-target",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Delete target",
		Type:            types.ConnectorTypeFeishu,
	}
	other := &types.DataSource{
		ID:              "ds-delete-other",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		Name:            "Other data source",
		Type:            types.ConnectorTypeFeishu,
	}
	require.NoError(t, repo.Create(ctx, target))
	require.NoError(t, repo.Create(ctx, other))

	require.NoError(t, repo.Delete(ctx, target.ID))

	var deleted types.DataSource
	require.NoError(t, db.Unscoped().First(&deleted, "id = ?", target.ID).Error)
	assert.True(t, deleted.DeletedAt.Valid)

	found, err := repo.FindByID(ctx, target.ID)
	assert.Error(t, err)
	assert.Nil(t, found)

	untouched, err := repo.FindByID(ctx, other.ID)
	require.NoError(t, err)
	assert.Equal(t, other.ID, untouched.ID)
}

func TestSyncLogRepositoryUpdateResultClearsErrorMessage(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	finishedAt := time.Now().UTC()
	result := types.JSON(`{"total":0}`)

	log := &types.SyncLog{
		ID:           "log-1",
		DataSourceID: "ds-1",
		TenantID:     1,
		Status:       types.SyncLogStatusFailed,
		ErrorMessage: "previous failure",
		ItemsTotal:   1,
		ItemsFailed:  1,
	}
	require.NoError(t, repo.Create(context.Background(), log))

	log.Status = types.SyncLogStatusSuccess
	log.ErrorMessage = ""
	log.FinishedAt = &finishedAt
	log.ItemsTotal = 0
	log.ItemsFailed = 0
	log.Result = result
	require.NoError(t, repo.UpdateResult(context.Background(), log))

	var stored types.SyncLog
	require.NoError(t, db.First(&stored, "id = ?", log.ID).Error)
	assert.Equal(t, types.SyncLogStatusSuccess, stored.Status)
	assert.Empty(t, stored.ErrorMessage)
	assert.Zero(t, stored.ItemsTotal)
	assert.Zero(t, stored.ItemsFailed)
	assert.Equal(t, result.ToString(), stored.Result.ToString())
	require.NotNil(t, stored.FinishedAt)
}

func TestSyncLogRepositoryAsyncParseConvergence(t *testing.T) {
	ctx := context.Background()

	t.Run("converges to success when all async parses succeed", func(t *testing.T) {
		db := setupDataSourceRepoTestDB(t)
		dsRepo := NewDataSourceRepository(db)
		logRepo := NewSyncLogRepository(db).(*SyncLogRepository)

		require.NoError(t, dsRepo.Create(ctx, &types.DataSource{
			ID: "ds-1", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Feishu", Type: types.ConnectorTypeFeishu,
		}))
		require.NoError(t, logRepo.Create(ctx, &types.SyncLog{
			ID: "log-1", DataSourceID: "ds-1", TenantID: 1, Status: types.SyncLogStatusRunning,
		}))

		// A redelivered terminal notification before enumeration must only count once.
		for range 2 {
			require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-1", true, nil, "doc-1:1"))
		}

		// Enumeration finishes with 2 enqueued docs
		updated, err := logRepo.FinalizeAsyncEnumeration(ctx, "log-1", &types.SyncResult{
			Total: 2, Created: 2,
		}, 2)
		require.NoError(t, err)
		assert.Equal(t, types.SyncLogStatusRunning, updated.Status)
		assert.Nil(t, updated.FinishedAt)
		res, err := updated.ParseResult()
		require.NoError(t, err)
		require.NotNil(t, res.AsyncParse)
		assert.Equal(t, 1, res.AsyncParse.Pending)
		assert.Equal(t, 1, res.AsyncParse.Succeeded)

		// Worker 2 completes -> drains to success
		require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-1", true, nil))
		stored, err := logRepo.FindByID(ctx, "log-1")
		require.NoError(t, err)
		assert.Equal(t, types.SyncLogStatusSuccess, stored.Status)
		assert.NotNil(t, stored.FinishedAt)
		assert.Zero(t, stored.ItemsFailed)
	})

	t.Run("converges to partial on isolated failure and failed when all fail", func(t *testing.T) {
		db := setupDataSourceRepoTestDB(t)
		dsRepo := NewDataSourceRepository(db)
		logRepo := NewSyncLogRepository(db).(*SyncLogRepository)

		require.NoError(t, dsRepo.Create(ctx, &types.DataSource{
			ID: "ds-2", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Feishu", Type: types.ConnectorTypeFeishu,
		}))
		require.NoError(t, logRepo.Create(ctx, &types.SyncLog{
			ID: "log-partial", DataSourceID: "ds-2", TenantID: 1, Status: types.SyncLogStatusRunning,
		}))
		_, err := logRepo.FinalizeAsyncEnumeration(ctx, "log-partial", &types.SyncResult{Total: 2, Created: 2}, 2)
		require.NoError(t, err)

		require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-partial", true, nil))
		require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-partial", false, &types.SyncItemError{
			Title: "bad.doc", Code: "parse_failed", Message: "boom",
		}))

		stored, err := logRepo.FindByID(ctx, "log-partial")
		require.NoError(t, err)
		assert.Equal(t, types.SyncLogStatusPartial, stored.Status)
		assert.Equal(t, 1, stored.ItemsFailed)

		// All-failed run converges to failed + sets DataSource to error
		require.NoError(t, logRepo.Create(ctx, &types.SyncLog{
			ID: "log-all-fail", DataSourceID: "ds-2", TenantID: 1, Status: types.SyncLogStatusRunning,
		}))
		_, err = logRepo.FinalizeAsyncEnumeration(ctx, "log-all-fail", &types.SyncResult{Total: 1, Created: 1}, 1)
		require.NoError(t, err)
		require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-all-fail", false, &types.SyncItemError{
			Title: "only.doc", Code: "parse_failed", Message: "boom",
		}))

		storedFail, err := logRepo.FindByID(ctx, "log-all-fail")
		require.NoError(t, err)
		assert.Equal(t, types.SyncLogStatusFailed, storedFail.Status)
		ds, err := dsRepo.FindByID(ctx, "ds-2")
		require.NoError(t, err)
		assert.Equal(t, types.DataSourceStatusError, ds.Status)
	})

	t.Run("enforces consecutive async failure circuit breaker of 10", func(t *testing.T) {
		db := setupDataSourceRepoTestDB(t)
		dsRepo := NewDataSourceRepository(db)
		logRepo := NewSyncLogRepository(db).(*SyncLogRepository)

		require.NoError(t, dsRepo.Create(ctx, &types.DataSource{
			ID: "ds-3", TenantID: 1, KnowledgeBaseID: "kb-1", Name: "Feishu", Type: types.ConnectorTypeFeishu,
		}))
		require.NoError(t, logRepo.Create(ctx, &types.SyncLog{
			ID: "log-cb", DataSourceID: "ds-3", TenantID: 1, Status: types.SyncLogStatusRunning,
		}))
		_, err := logRepo.FinalizeAsyncEnumeration(ctx, "log-cb", &types.SyncResult{Total: 11, Created: 11}, 11)
		require.NoError(t, err)

		// 1 success followed by 10 consecutive failures -> status must be failed (not partial)
		require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-cb", true, nil))
		for i := 0; i < 10; i++ {
			require.NoError(t, logRepo.RecordAsyncParseOutcome(ctx, "log-cb", false, &types.SyncItemError{
				Title: "doc", Code: "parse_failed", Message: "err",
			}))
		}

		stored, err := logRepo.FindByID(ctx, "log-cb")
		require.NoError(t, err)
		assert.Equal(t, types.SyncLogStatusFailed, stored.Status)
		assert.Contains(t, stored.ErrorMessage, "consecutive async parse failure limit")
	})
}

func TestManualAndScheduledAdmissionShareOneActiveRun(t *testing.T) {
	ctx := context.Background()
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db).(*SyncLogRepository)
	require.NoError(t, NewDataSourceRepository(db).Create(ctx, &types.DataSource{ID: "src", TenantID: 11, KnowledgeBaseID: "kb", Name: "source", Type: types.ConnectorTypeFeishu}))
	first := &types.SyncLog{ID: "a", DataSourceID: "src", TenantID: 11, Status: types.SyncLogStatusRunning}
	next := &types.SyncLog{ID: "b", DataSourceID: "src", TenantID: 11, Status: types.SyncLogStatusRunning}
	require.NoError(t, repo.CreateIfIdle(ctx, first))
	require.ErrorIs(t, repo.CreateIfIdle(ctx, next), types.ErrSyncAlreadyRunning)
	first.Status = types.SyncLogStatusSuccess
	require.NoError(t, repo.Update(ctx, first))
	require.NoError(t, repo.CreateIfIdle(ctx, next))
}
