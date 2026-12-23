package service

import (
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestPrepareWikiFolderImport(t *testing.T) {
	nodes := []types.WikiFolderTreeNode{{Name: " 手机 ", Children: []types.WikiFolderTreeNode{{Name: "屏幕"}}}, {Name: "电脑"}}
	rows, err := prepareWikiFolderImport("kb", 7, nodes)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Equal(t, "手机/屏幕", rows[1].Path)
	require.Equal(t, rows[0].ID, rows[1].ParentID)
	require.Equal(t, 2, rows[1].Depth)
	require.Equal(t, 1, rows[2].SortOrder)
	require.Equal(t, uint64(7), rows[1].TenantID)
	for _, input := range [][]types.WikiFolderTreeNode{
		nil, {{Name: " "}}, {{Name: "a/b"}}, {{Name: "a"}, {Name: " a "}}, {{Name: strings.Repeat("字", 256)}},
	} {
		_, err := prepareWikiFolderImport("kb", 7, input)
		require.Error(t, err)
	}
	deep := []types.WikiFolderTreeNode{{Name: "leaf"}}
	for i := 0; i < 16; i++ {
		deep = []types.WikiFolderTreeNode{{Name: "level", Children: deep}}
	}
	_, err = prepareWikiFolderImport("kb", 7, deep)
	require.ErrorContains(t, err, "depth")
}
