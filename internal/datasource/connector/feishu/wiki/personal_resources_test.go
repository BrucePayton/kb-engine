package wiki

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDelegatedListResourcesIncludesPersonalWikiLibrary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "Bearer user-token", req.Header.Get("Authorization"))
		switch req.URL.Path {
		case "/open-apis/wiki/v2/spaces":
			writeJSON(w, core.WikiSpaceListResponse{
				ApiResponse: core.ApiResponse{Code: 0},
				Data:        core.WikiSpaceListData{Items: []core.WikiSpace{{SpaceID: "team-space", Name: "团队空间"}}},
			})
		case "/open-apis/wiki/v2/spaces/my_library":
			require.Equal(t, "zh", req.URL.Query().Get("lang"))
			writeJSON(w, map[string]interface{}{
				"code": 0, "data": map[string]interface{}{"space": map[string]interface{}{
					"space_id": "personal-space", "name": "我的文档库", "space_type": "my_library", "visibility": "private",
				}},
			})
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	config := &types.DataSourceConfig{
		Type: types.ConnectorTypeFeishu,
		Credentials: map[string]interface{}{
			"user_access_token": "user-token", "base_url": server.URL,
		},
		Settings: map[string]interface{}{"auth_mode": "user_delegated"},
	}
	resources, err := NewConnector(core.RegionFeishu).ListResources(context.Background(), config, "")
	require.NoError(t, err)
	require.Len(t, resources, 2)
	require.Equal(t, "personal-space", resources[0].ExternalID)
	require.Equal(t, "我的文档库", resources[0].Name)
	require.Equal(t, "team-space", resources[1].ExternalID)
}
