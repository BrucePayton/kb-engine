package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// insertKnowledgeInKB seeds a knowledge row in the given KB with the given
// parse_status so we can assert the list filter's visibility rules.
func insertKnowledgeInKB(t *testing.T, db *gorm.DB, tenantID uint64, kbID, status string) string {
	t.Helper()
	id := uuid.New().String()
	require.NoError(t, db.Exec(`
		INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, source, parse_status)
		VALUES (?, ?, ?, 'file', 'list-filter-test', 'manual', ?)
	`, id, tenantID, kbID, status).Error)
	return id
}

// TestListPaged_ExcludesDeletingByDefault documents the fix for issue #2192:
// a knowledge row that is mid-deletion (parse_status = 'deleting') must not
// appear in the default document list, otherwise a successful async delete
// keeps showing the entry until the row is physically gone. Rows in other
// states (including the terminal 'failed' a stuck delete resolves to) stay
// visible, and an explicit parse_status=deleting filter can still surface them.
func TestListPaged_ExcludesDeletingByDefault(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db).(*knowledgeRepository)
	ctx := context.Background()

	const tenantID = uint64(1)
	kbID := uuid.New().String()

	completedID := insertKnowledgeInKB(t, db, tenantID, kbID, "completed")
	failedID := insertKnowledgeInKB(t, db, tenantID, kbID, "failed")
	deletingID := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusDeleting)

	page := &types.Pagination{Page: 1, PageSize: 100}

	// Default listing (no explicit parse_status): deleting rows are hidden.
	rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(
		ctx, tenantID, kbID, page, types.KnowledgeListFilter{},
	)
	require.NoError(t, err)
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	assert.ElementsMatch(t, []string{completedID, failedID}, ids,
		"default list must include completed + failed but exclude deleting")
	assert.Equal(t, int64(2), total, "count must match the filtered rows")

	// Explicit parse_status=deleting still surfaces the in-flight row so
	// operators / tooling can inspect stuck deletes.
	rows, total, err = repo.ListPagedKnowledgeByKnowledgeBaseID(
		ctx, tenantID, kbID, page,
		types.KnowledgeListFilter{ParseStatus: types.ParseStatusDeleting},
	)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, deletingID, rows[0].ID)
	assert.Equal(t, int64(1), total)
}

// The deletion UI must use the exact-ID batch endpoint: a row missing from
// the default list may only be hidden while cleanup is still in progress.
func TestGetKnowledgeBatch_TracksDeletionUntilSoftDelete(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db).(*knowledgeRepository)
	ctx := context.Background()
	kbID := uuid.New().String()
	id := insertKnowledgeInKB(t, db, 1, kbID, types.ParseStatusDeleting)
	otherTenantID := insertKnowledgeInKB(t, db, 2, kbID, types.ParseStatusDeleting)

	rows, err := repo.GetKnowledgeBatch(ctx, 1, []string{id, otherTenantID})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, id, rows[0].ID)
	assert.Equal(t, types.ParseStatusDeleting, rows[0].ParseStatus)

	updated, err := repo.UpdateActiveDeletingKnowledgeColumns(ctx, 1, kbID, id, map[string]interface{}{
		"parse_status": types.ParseStatusFailed,
	})
	require.NoError(t, err)
	require.True(t, updated)
	rows, err = repo.GetKnowledgeBatch(ctx, 1, []string{id})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, types.ParseStatusFailed, rows[0].ParseStatus)

	require.NoError(t, repo.DeleteKnowledgeList(ctx, 1, []string{id}))
	rows, err = repo.GetKnowledgeBatch(ctx, 1, []string{id})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestListPaged_FiltersDisplayStatusBeforePagination(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db)
	ctx := context.Background()
	tenantID := uint64(1)
	kbID := uuid.New().String()

	completed := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCompleted)
	finalizingReady := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusFinalizing)
	require.NoError(t, db.Exec("UPDATE knowledges SET enable_status = ? WHERE id = ?", "enabled", finalizingReady).Error)
	finalizingPending := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusFinalizing)
	require.NoError(t, db.Exec("UPDATE knowledges SET enable_status = ? WHERE id = ?", "disabled", finalizingPending).Error)
	processing := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusProcessing)
	pending := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusPending)
	failed := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusFailed)
	cancelled := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCancelled)
	insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusDeleting)
	insertKnowledgeInKB(t, db, tenantID+1, kbID, types.ParseStatusCompleted)

	for status, want := range map[types.KnowledgeListDisplayStatus][]string{
		types.KnowledgeListDisplayReady:      {completed, finalizingReady},
		types.KnowledgeListDisplayProcessing: {processing, finalizingPending},
		types.KnowledgeListDisplayPending:    {pending},
		types.KnowledgeListDisplayError:      {failed, cancelled},
	} {
		t.Run(string(status), func(t *testing.T) {
			var found []string
			for page := 1; page <= len(want); page++ {
				rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(
					ctx, tenantID, kbID, &types.Pagination{Page: page, PageSize: 1},
					types.KnowledgeListFilter{DisplayStatus: status},
				)
				require.NoError(t, err)
				require.Equal(t, int64(len(want)), total)
				require.Len(t, rows, 1)
				found = append(found, rows[0].ID)
			}
			assert.ElementsMatch(t, want, found)
		})
	}

	rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(
		ctx, tenantID, kbID, &types.Pagination{Page: 1, PageSize: 10},
		types.KnowledgeListFilter{
			DisplayStatus: types.KnowledgeListDisplayReady,
			ParseStatus:   types.ParseStatusFinalizing,
		},
	)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	assert.Equal(t, []string{finalizingReady}, knowledgeIDs(rows))
}

func TestListPaged_CountsCurrentTextChunksAndCharacters(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		checkPagedTextChunkStats(t, setupKnowledgeTestDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := integrationEnv(t, "WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

		// Keep temporary tables on one connection and roll back all fixture writes.
		tx := db.Begin()
		require.NoError(t, tx.Error)
		t.Cleanup(func() { require.NoError(t, tx.Rollback().Error) })
		require.NoError(t, tx.Exec(`
			CREATE TEMP TABLE knowledges (
				id TEXT PRIMARY KEY, tenant_id BIGINT, knowledge_base_id TEXT,
				type TEXT, title TEXT, source TEXT, parse_status TEXT,
				created_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ
			);
			CREATE TEMP TABLE chunks (
				knowledge_id TEXT, tenant_id BIGINT, knowledge_base_id TEXT,
				chunk_type TEXT, content TEXT, deleted_at TIMESTAMPTZ
			);
		`).Error)
		checkPagedTextChunkStats(t, tx)
	})
}

func checkPagedTextChunkStats(t *testing.T, db *gorm.DB) {
	t.Helper()
	repo := NewKnowledgeRepository(db)
	tenantID := uint64(1)
	kbID := uuid.New().String()
	knowledgeID := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCompleted)
	emptyID := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCompleted)
	nextPageID := insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCompleted)

	for index, id := range []string{knowledgeID, emptyID, nextPageID} {
		createdAt := time.Date(2026, time.January, 3-index, 0, 0, 0, 0, time.UTC)
		require.NoError(t, db.Exec("UPDATE knowledges SET created_at = ? WHERE id = ?", createdAt, id).Error)
	}
	require.NoError(t, db.Exec(`
		INSERT INTO chunks (knowledge_id, tenant_id, knowledge_base_id, chunk_type, content, deleted_at)
		VALUES (?, ?, ?, ?, '安全', NULL),
		       (?, ?, ?, ?, ' check', NULL),
		       (?, ?, ?, ?, 'ignored', CURRENT_TIMESTAMP),
		       (?, ?, ?, ?, 'ignored', NULL),
		       (?, ?, ?, ?, 'ignored', NULL),
		       (?, ?, ?, ?, 'ignored', NULL),
		       (?, ?, ?, ?, 'next page', NULL)
	`, knowledgeID, tenantID, kbID, types.ChunkTypeText,
		knowledgeID, tenantID, kbID, types.ChunkTypeText,
		knowledgeID, tenantID, kbID, types.ChunkTypeText,
		knowledgeID, tenantID, kbID, types.ChunkTypeSummary,
		knowledgeID, tenantID+1, kbID, types.ChunkTypeText,
		knowledgeID, tenantID, uuid.NewString(), types.ChunkTypeText,
		nextPageID, tenantID, kbID, types.ChunkTypeText).Error)

	rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(context.Background(), tenantID, kbID,
		&types.Pagination{Page: 1, PageSize: 2}, types.KnowledgeListFilter{})
	require.NoError(t, err)
	require.Equal(t, int64(3), total)
	require.Equal(t, []string{knowledgeID, emptyID}, knowledgeIDs(rows))
	assert.Equal(t, int64(2), rows[0].ChunkCount)
	assert.Equal(t, int64(8), rows[0].CharCount)
	assert.Zero(t, rows[1].ChunkCount)
	assert.Zero(t, rows[1].CharCount)

	rows, total, err = repo.ListPagedKnowledgeByKnowledgeBaseID(context.Background(), tenantID, kbID,
		&types.Pagination{Page: 2, PageSize: 2}, types.KnowledgeListFilter{})
	require.NoError(t, err)
	require.Equal(t, int64(3), total)
	require.Equal(t, []string{nextPageID}, knowledgeIDs(rows))
	assert.Equal(t, int64(1), rows[0].ChunkCount)
	assert.Equal(t, int64(9), rows[0].CharCount)
}

func TestListPaged_ReturnsChunkStatsQueryError(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db)
	tenantID := uint64(1)
	kbID := uuid.NewString()
	insertKnowledgeInKB(t, db, tenantID, kbID, types.ParseStatusCompleted)
	require.NoError(t, db.Exec("DROP TABLE chunks").Error)

	rows, _, err := repo.ListPagedKnowledgeByKnowledgeBaseID(context.Background(), tenantID, kbID,
		&types.Pagination{Page: 1, PageSize: 1}, types.KnowledgeListFilter{})
	require.Error(t, err)
	assert.Empty(t, rows)

	rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(context.Background(), tenantID, kbID,
		&types.Pagination{Page: 2, PageSize: 1}, types.KnowledgeListFilter{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Empty(t, rows)
}
