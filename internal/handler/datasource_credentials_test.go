package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubDataSourceCredentialsService struct {
	interfaces.DataSourceService
	getDataSource               func(ctx context.Context, id string) (*types.DataSource, error)
	updateDataSourceCredentials func(ctx context.Context, id string, credentials map[string]interface{}) (*types.DataSource, error)
	clearDataSourceCredentials  func(ctx context.Context, id string) error
}

func (s *stubDataSourceCredentialsService) GetDataSource(ctx context.Context, id string) (*types.DataSource, error) {
	if s.getDataSource != nil {
		return s.getDataSource(ctx, id)
	}
	return nil, nil
}

func (s *stubDataSourceCredentialsService) UpdateDataSourceCredentials(
	ctx context.Context,
	id string,
	credentials map[string]interface{},
) (*types.DataSource, error) {
	if s.updateDataSourceCredentials != nil {
		return s.updateDataSourceCredentials(ctx, id, credentials)
	}
	return nil, nil
}

func (s *stubDataSourceCredentialsService) ClearDataSourceCredentials(ctx context.Context, id string) error {
	if s.clearDataSourceCredentials != nil {
		return s.clearDataSourceCredentials(ctx, id)
	}
	return nil
}

func newDataSourceCredentialsTestRouter(h *DataSourceCredentialsHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.Use(func(c *gin.Context) {
		if tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64); ok {
			c.Set(types.TenantIDContextKey.String(), tenantID)
		}
		c.Next()
	})
	r.PUT("/datasource/:id/credentials", h.Put)
	r.DELETE("/datasource/:id/credentials/:field", h.DeleteField)
	return r
}

func withDSCredsCtx(req *http.Request, tenantID uint64, scope *types.TenantAPIKeyScope) *http.Request {
	ctx := context.WithValue(req.Context(), types.TenantIDContextKey, tenantID)
	if scope != nil {
		ctx = types.WithTenantAPIKeyScope(ctx, *scope)
	}
	return req.WithContext(ctx)
}

func TestDataSourceCredentials_KBScopedAPIKeyEnforcesKBAllowList(t *testing.T) {
	const tenantID = uint64(42)

	kbSvc := &stubKBServiceForDS{
		getByID: func(_ context.Context, id string) (*types.KnowledgeBase, error) {
			return &types.KnowledgeBase{ID: id, TenantID: tenantID}, nil
		},
	}

	makeDS := func(id, kbID string) *types.DataSource {
		cfg, _ := json.Marshal(types.DataSourceConfig{
			Credentials: map[string]interface{}{"app_id": "cli_1", "app_secret": "sec_1"},
		})
		return &types.DataSource{
			ID:              id,
			TenantID:        tenantID,
			KnowledgeBaseID: kbID,
			Type:            types.ConnectorTypeFeishu,
			Config:          cfg,
		}
	}

	t.Run("Put rejects out-of-scope KB in same tenant with 403", func(t *testing.T) {
		updateCalled := false
		svc := &stubDataSourceCredentialsService{
			getDataSource: func(_ context.Context, id string) (*types.DataSource, error) {
				return makeDS(id, "kb-other"), nil
			},
			updateDataSourceCredentials: func(_ context.Context, _ string, _ map[string]interface{}) (*types.DataSource, error) {
				updateCalled = true
				return nil, nil
			},
		}
		h := NewDataSourceCredentialsHandler(svc, kbSvc)
		r := newDataSourceCredentialsTestRouter(h)

		body := `{"credentials":{"app_id":"cli_new","app_secret":"sec_new"}}`
		req := httptest.NewRequest(http.MethodPut, "/datasource/ds-other/credentials", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req = withDSCredsCtx(req, tenantID, &types.TenantAPIKeyScope{
			KnowledgeBaseIDs: types.StringArray{"kb-allowed"},
			Capabilities:     types.StringArray{string(types.APIKeyCapabilityManageDataSources)},
		})

		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		require.False(t, updateCalled, "UpdateDataSourceCredentials must not be called for out-of-scope KB")
	})

	t.Run("DeleteField rejects out-of-scope KB in same tenant with 403", func(t *testing.T) {
		clearCalled := false
		svc := &stubDataSourceCredentialsService{
			getDataSource: func(_ context.Context, id string) (*types.DataSource, error) {
				return makeDS(id, "kb-other"), nil
			},
			clearDataSourceCredentials: func(_ context.Context, _ string) error {
				clearCalled = true
				return nil
			},
		}
		h := NewDataSourceCredentialsHandler(svc, kbSvc)
		r := newDataSourceCredentialsTestRouter(h)

		req := httptest.NewRequest(http.MethodDelete, "/datasource/ds-other/credentials/credentials", nil)
		req = withDSCredsCtx(req, tenantID, &types.TenantAPIKeyScope{
			KnowledgeBaseIDs: types.StringArray{"kb-allowed"},
			Capabilities:     types.StringArray{string(types.APIKeyCapabilityManageDataSources)},
		})

		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		require.False(t, clearCalled, "ClearDataSourceCredentials must not be called for out-of-scope KB")
	})

	t.Run("Put and DeleteField succeed for allow-listed KB", func(t *testing.T) {
		updateCalled := false
		clearCalled := false
		svc := &stubDataSourceCredentialsService{
			getDataSource: func(_ context.Context, id string) (*types.DataSource, error) {
				return makeDS(id, "kb-allowed"), nil
			},
			updateDataSourceCredentials: func(_ context.Context, id string, _ map[string]interface{}) (*types.DataSource, error) {
				updateCalled = true
				return makeDS(id, "kb-allowed"), nil
			},
			clearDataSourceCredentials: func(_ context.Context, _ string) error {
				clearCalled = true
				return nil
			},
		}
		h := NewDataSourceCredentialsHandler(svc, kbSvc)
		r := newDataSourceCredentialsTestRouter(h)

		scope := &types.TenantAPIKeyScope{
			KnowledgeBaseIDs: types.StringArray{"kb-allowed"},
			Capabilities:     types.StringArray{string(types.APIKeyCapabilityManageDataSources)},
		}

		putBody := `{"credentials":{"app_id":"cli_1","app_secret":"sec_1"}}`
		putReq := httptest.NewRequest(http.MethodPut, "/datasource/ds-1/credentials", bytes.NewBufferString(putBody))
		putReq.Header.Set("Content-Type", "application/json")
		putReq = withDSCredsCtx(putReq, tenantID, scope)
		putResp := httptest.NewRecorder()
		r.ServeHTTP(putResp, putReq)
		require.Equal(t, http.StatusOK, putResp.Code, putResp.Body.String())
		require.True(t, updateCalled)
		require.NotContains(t, putResp.Body.String(), "sec_1")

		delReq := httptest.NewRequest(http.MethodDelete, "/datasource/ds-1/credentials/credentials", nil)
		delReq = withDSCredsCtx(delReq, tenantID, scope)
		delResp := httptest.NewRecorder()
		r.ServeHTTP(delResp, delReq)
		require.Equal(t, http.StatusNoContent, delResp.Code, delResp.Body.String())
		require.True(t, clearCalled)
	})

	t.Run("Cross-tenant KB returns 404 even with unrestricted API key", func(t *testing.T) {
		foreignKBSvc := &stubKBServiceForDS{
			getByID: func(_ context.Context, id string) (*types.KnowledgeBase, error) {
				return &types.KnowledgeBase{ID: id, TenantID: tenantID + 1}, nil
			},
		}
		svc := &stubDataSourceCredentialsService{
			getDataSource: func(_ context.Context, id string) (*types.DataSource, error) {
				return makeDS(id, "kb-foreign"), nil
			},
		}
		h := NewDataSourceCredentialsHandler(svc, foreignKBSvc)
		r := newDataSourceCredentialsTestRouter(h)

		req := httptest.NewRequest(http.MethodDelete, "/datasource/ds-foreign/credentials/credentials", nil)
		req = withDSCredsCtx(req, tenantID, &types.TenantAPIKeyScope{
			Capabilities: types.StringArray{string(types.APIKeyCapabilityManageDataSources)},
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	})
}
