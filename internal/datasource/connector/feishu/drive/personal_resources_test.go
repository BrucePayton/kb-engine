package drive

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDelegatedListResourcesStartsAtPersonalDriveRoot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "/open-apis/drive/v1/files", req.URL.Path)
		require.Empty(t, req.URL.Query().Get("folder_token"))
		require.Equal(t, "Bearer user-token", req.Header.Get("Authorization"))
		writeJSON(w, core.DriveFileListResponse{
			ApiResponse: core.ApiResponse{Code: 0},
			Data:        core.DriveFileListData{Files: []core.DriveFile{{Token: "doc-1", Name: "个人文档", Type: "docx"}}},
		})
	}))
	defer server.Close()

	config := &types.DataSourceConfig{
		Type: types.ConnectorTypeFeishuDrive,
		Credentials: map[string]interface{}{
			"user_access_token": "user-token", "base_url": server.URL,
		},
		Settings: map[string]interface{}{"auth_mode": "user_delegated"},
	}
	connector := NewDriveConnector(core.RegionFeishuDrive)
	roots, err := connector.ListResources(context.Background(), config, "")
	require.NoError(t, err)
	require.Len(t, roots, 2)
	require.Equal(t, personalDriveRootID, roots[0].ExternalID)
	require.Equal(t, "drive_root", roots[0].Type)
	require.Equal(t, accessibleDriveRootID, roots[1].ExternalID)
	require.Equal(t, "drive_scope", roots[1].Type)

	children, err := connector.ListResources(context.Background(), config, personalDriveRootID)
	require.NoError(t, err)
	require.Len(t, children, 1)
	require.Equal(t, personalDriveRootID+core.FeishuWikiNodeResourceSeparator+"doc-1", children[0].ExternalID)
	require.Equal(t, personalDriveRootID, children[0].ParentID)
}

func TestDelegatedListResourcesIncludesDocumentsVisibleOutsidePersonalRoot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "Bearer user-token", req.Header.Get("Authorization"))
		switch req.URL.Path {
		case "/open-apis/search/v2/doc_wiki/search":
			writeJSON(w, core.DriveDocumentSearchResponse{
				ApiResponse: core.ApiResponse{Code: 0},
				Data: core.DriveDocumentSearchData{
					Total: 1,
					Results: []core.DriveDocumentSearchResult{{
						TitleHighlighted: "<h>共享</h>方案",
						EntityType:       "DOCX",
						ResultMeta: core.DriveDocumentSearchMeta{
							DocTypes: "DOCX", Token: "shared-doc", URL: "https://example.feishu.cn/docx/shared-doc",
						},
					}},
				},
			})
		default:
			t.Fatalf("unexpected path %q", req.URL.Path)
		}
	}))
	defer server.Close()

	config := &types.DataSourceConfig{
		Type: types.ConnectorTypeFeishuDrive,
		Credentials: map[string]interface{}{
			"user_access_token": "user-token", "base_url": server.URL,
		},
		Settings: map[string]interface{}{"auth_mode": "user_delegated"},
	}
	connector := NewDriveConnector(core.RegionFeishuDrive)
	resources, err := connector.ListResources(context.Background(), config, accessibleDriveRootID)
	require.NoError(t, err)
	require.Len(t, resources, 1)
	require.Equal(t, accessibleDriveRootID+core.FeishuWikiNodeResourceSeparator+"shared-doc", resources[0].ExternalID)
	require.Equal(t, accessibleDriveRootID, resources[0].ParentID)
	require.Equal(t, "共享方案", resources[0].Name)
}
