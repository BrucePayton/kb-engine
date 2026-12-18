package repository

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ImportFolders atomically merges a parent-first tree. Existing rows are never
// renamed or removed. DO NOTHING + re-read also handles concurrent imports.
func (r *wikiPageRepository) ImportFolders(ctx context.Context, folders []*types.WikiFolder) (*types.WikiFolderImportResult, error) {
	result := &types.WikiFolderImportResult{Folders: make([]*types.WikiFolder, 0, len(folders))}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		resolved := map[string]string{"": ""}
		for _, input := range folders {
			folder := *input
			folder.ParentID = resolved[input.ParentID]
			insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&folder)
			if insert.Error != nil {
				return insert.Error
			}
			if insert.RowsAffected == 0 {
				var existing types.WikiFolder
				if err := tx.Where("knowledge_base_id = ? AND parent_id = ? AND name = ? AND deleted_at IS NULL", folder.KnowledgeBaseID, folder.ParentID, folder.Name).First(&existing).Error; err != nil {
					return err
				}
				folder = existing
				result.ReusedCount++
			} else {
				result.CreatedCount++
			}
			resolved[input.ID] = folder.ID
			result.Folders = append(result.Folders, &folder)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
