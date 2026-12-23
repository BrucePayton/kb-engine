package service

import (
	"context"
	"fmt"
	"unicode/utf8"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// ImportFolders validates the entire tree before a single transactional write.
func (s *wikiPageService) ImportFolders(ctx context.Context, kbID string, tenantID uint64, nodes []types.WikiFolderTreeNode) (*types.WikiFolderImportResult, error) {
	folders, err := prepareWikiFolderImport(kbID, tenantID, nodes)
	if err != nil {
		return nil, apperrors.NewBadRequestError(err.Error())
	}
	return s.repo.ImportFolders(ctx, folders)
}

func prepareWikiFolderImport(kbID string, tenantID uint64, nodes []types.WikiFolderTreeNode) ([]*types.WikiFolder, error) {
	if len(nodes) == 0 {
		return nil, fmt.Errorf("folders must not be empty")
	}
	folders := make([]*types.WikiFolder, 0)
	var walk func([]types.WikiFolderTreeNode, string, string, int) error
	walk = func(nodes []types.WikiFolderTreeNode, parentID, parentPath string, depth int) error {
		if len(nodes) > 0 && depth > 16 {
			return fmt.Errorf("folder tree exceeds maximum depth of 16")
		}
		seen := map[string]bool{}
		for i, node := range nodes {
			name, err := validateFolderName(node.Name)
			if err != nil {
				return err
			}
			if utf8.RuneCountInString(name) > 255 {
				return fmt.Errorf("folder name exceeds 255 characters")
			}
			if seen[name] {
				return fmt.Errorf("duplicate sibling folder %q", name)
			}
			seen[name] = true
			path := name
			if parentPath != "" {
				path = parentPath + "/" + name
			}
			if utf8.RuneCountInString(path) > 1024 {
				return fmt.Errorf("folder path exceeds 1024 characters")
			}
			if len(folders) >= 1000 {
				return fmt.Errorf("folder tree exceeds maximum of 1000 nodes")
			}
			folder := &types.WikiFolder{ID: uuid.NewString(), TenantID: tenantID, KnowledgeBaseID: kbID, ParentID: parentID, Name: name, Path: path, Depth: depth, SortOrder: i}
			folders = append(folders, folder)
			if err := walk(node.Children, folder.ID, path, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(nodes, "", "", 1); err != nil {
		return nil, err
	}
	return folders, nil
}
