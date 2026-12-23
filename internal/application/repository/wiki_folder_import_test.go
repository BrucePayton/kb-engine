package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestImportFoldersMergesAndRollsBack(t *testing.T) {
	db := setupWikiPagesTestDB(t)
	require.NoError(t, db.Exec("CREATE UNIQUE INDEX folder_unique ON wiki_folders (knowledge_base_id, parent_id, name) WHERE deleted_at IS NULL").Error)
	repo := NewWikiPageRepository(db)
	ctx := context.Background()
	rows := []*types.WikiFolder{
		{ID: "root", TenantID: 1, KnowledgeBaseID: "kb", Name: "Root", Path: "Root", Depth: 1},
		{ID: "child", TenantID: 1, KnowledgeBaseID: "kb", ParentID: "root", Name: "Child", Path: "Root/Child", Depth: 2},
	}
	r, err := repo.ImportFolders(ctx, rows)
	require.NoError(t, err)
	require.Equal(t, 2, r.CreatedCount)
	rows[0].ID = "new-root"
	rows[1].ID = "new-child"
	rows[1].ParentID = "new-root"
	r, err = repo.ImportFolders(ctx, rows)
	require.NoError(t, err)
	require.Equal(t, 0, r.CreatedCount)
	require.Equal(t, 2, r.ReusedCount)
	require.Equal(t, "root", r.Folders[1].ParentID)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_import BEFORE INSERT ON wiki_folders WHEN NEW.name = 'Fail' BEGIN SELECT RAISE(ABORT, 'injected failure'); END").Error)
	_, err = repo.ImportFolders(ctx, []*types.WikiFolder{
		{ID: "third", KnowledgeBaseID: "kb", Name: "Third"},
		{ID: "fail", KnowledgeBaseID: "kb", Name: "Fail"},
	})
	require.Error(t, err)
	var count int64
	require.NoError(t, db.Model(&types.WikiFolder{}).Count(&count).Error)
	require.Equal(t, int64(2), count)
}
