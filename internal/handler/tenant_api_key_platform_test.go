package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type platformKeyTestTenantService struct {
	interfaces.TenantService
	tenants map[uint64]*types.Tenant
}

func (s *platformKeyTestTenantService) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	if t, ok := s.tenants[id]; ok {
		return t, nil
	}
	return nil, repository.ErrTenantNotFound
}

type platformKeyTestUserService struct {
	interfaces.UserService
	usersByToken map[string]*types.User
}

func (s *platformKeyTestUserService) ValidateToken(_ context.Context, token string) (*types.User, uint64, error) {
	if u, ok := s.usersByToken[token]; ok {
		return u, u.TenantID, nil
	}
	return nil, 0, context.Canceled
}

func (s *platformKeyTestUserService) GetUserByTenantID(_ context.Context, tenantID uint64) (*types.User, error) {
	return &types.User{
		ID:       "tenant-user",
		TenantID: tenantID,
		IsActive: true,
	}, nil
}

type platformKeyTestMemberService struct {
	interfaces.TenantMemberService
	roles map[string]types.TenantRole
}

func (s *platformKeyTestMemberService) GetMembership(_ context.Context, userID string, tenantID uint64) (*types.TenantMember, error) {
	if role, ok := s.roles[userID]; ok {
		return &types.TenantMember{
			UserID:   userID,
			TenantID: tenantID,
			Role:     role,
			Status:   types.TenantMemberStatusActive,
		}, nil
	}
	return nil, nil
}

type platformKeyTestKBService struct {
	interfaces.KnowledgeBaseService
	kbs map[string]*types.KnowledgeBase
}

func (s *platformKeyTestKBService) GetKnowledgeBaseByID(_ context.Context, id string) (*types.KnowledgeBase, error) {
	if kb, ok := s.kbs[id]; ok {
		return kb, nil
	}
	return nil, repository.ErrKnowledgeBaseNotFound
}

type platformAPIKeyTestHarness struct {
	engine          *gin.Engine
	apiKeySvc       interfaces.TenantAPIKeyService
	manageKey       string
	readOnlyKey     string
	missingCapKey   string
	tenantFullKey   string
	ownerJWTToken   string
}

func newPlatformAPIKeyTestHarness(t *testing.T) *platformAPIKeyTestHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))

	repo := repository.NewTenantAPIKeyRepository(db)
	apiKeySvc := service.NewTenantAPIKeyService(repo)
	ctx := context.Background()

	manageRes, err := apiKeySvc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		ScopeType:    types.APIKeyScopePlatform,
		Name:         "dsc-platform-manage",
		Capabilities: []string{string(types.APIKeyCapabilitySystemTenantsManage)},
	})
	require.NoError(t, err)

	readRes, err := apiKeySvc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		ScopeType:    types.APIKeyScopePlatform,
		Name:         "dsc-platform-read",
		Capabilities: []string{string(types.APIKeyCapabilitySystemTenantsRead)},
	})
	require.NoError(t, err)

	missingCapRes, err := apiKeySvc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		ScopeType:    types.APIKeyScopePlatform,
		Name:         "platform-settings-only",
		Capabilities: []string{string(types.APIKeyCapabilitySystemSettingsRead)},
	})
	require.NoError(t, err)

	tenantFullRes, err := apiKeySvc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID:   42,
		ScopeType:  types.APIKeyScopeTenant,
		Name:       "tenant-full",
		FullAccess: true,
	})
	require.NoError(t, err)

	tenantSvc := &platformKeyTestTenantService{
		tenants: map[uint64]*types.Tenant{
			42: {ID: 42, Name: "ws-42"},
			99: {ID: 99, Name: "ws-99"},
		},
	}
	const ownerJWT = "jwt-owner-42"
	userSvc := &platformKeyTestUserService{
		usersByToken: map[string]*types.User{
			ownerJWT: {ID: "owner-42", TenantID: 42, IsActive: true},
		},
	}
	memberSvc := &platformKeyTestMemberService{
		roles: map[string]types.TenantRole{
			"owner-42": types.TenantRoleOwner,
		},
	}
	kbSvc := &platformKeyTestKBService{
		kbs: map[string]*types.KnowledgeBase{
			"kb-42": {ID: "kb-42", TenantID: 42},
			"kb-99": {ID: "kb-99", TenantID: 99},
		},
	}

	rbacEnabled := true
	cfg := &config.Config{
		Tenant: &config.TenantConfig{EnableRBAC: &rbacEnabled},
	}
	h := NewTenantHandler(tenantSvc, apiKeySvc, userSvc, memberSvc, kbSvc, nil, cfg, nil, nil)

	gate := middleware.NewAPIKeyRouteAuthorizer()
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	v1 := engine.Group("/api/v1")
	v1.Use(middleware.Auth(tenantSvc, userSvc, memberSvc, apiKeySvc, cfg))
	v1.Use(gate.Middleware())

	tenantByID := v1.Group("/tenants/:id", middleware.RequirePathTenantMatch(cfg))
	register := func(method, rel string, policy middleware.APIKeyRoutePolicy, fn gin.HandlerFunc) {
		gate.Register(method, path.Join(tenantByID.BasePath(), rel), policy)
		tenantByID.Handle(method, rel, middleware.RequireRole(types.TenantRoleOwner, cfg), fn)
	}
	register(http.MethodGet, "/api-keys", middleware.APIKeyRoutePolicy{
		PlatformOnly: true,
		Capabilities: []types.APIKeyCapability{
			types.APIKeyCapabilitySystemTenantsRead,
			types.APIKeyCapabilitySystemTenantsManage,
		},
	}, h.ListAPIKeys)
	register(http.MethodPost, "/api-keys", middleware.APIKeyRoutePolicy{
		PlatformOnly: true,
		Capabilities: []types.APIKeyCapability{types.APIKeyCapabilitySystemTenantsManage},
	}, h.CreateAPIKey)
	register(http.MethodPut, "/api-keys/:key_id", middleware.APIKeyRoutePolicy{
		PlatformOnly: true,
		Capabilities: []types.APIKeyCapability{types.APIKeyCapabilitySystemTenantsManage},
	}, h.UpdateAPIKey)
	register(http.MethodDelete, "/api-keys/:key_id", middleware.APIKeyRoutePolicy{
		PlatformOnly: true,
		Capabilities: []types.APIKeyCapability{types.APIKeyCapabilitySystemTenantsManage},
	}, h.DeleteAPIKey)

	return &platformAPIKeyTestHarness{
		engine:        engine,
		apiKeySvc:     apiKeySvc,
		manageKey:     manageRes.Token,
		readOnlyKey:   readRes.Token,
		missingCapKey: missingCapRes.Token,
		tenantFullKey: tenantFullRes.Token,
		ownerJWTToken: ownerJWT,
	}
}

func (h *platformAPIKeyTestHarness) doAPIKeyRequest(
	method, url, apiKey, tenantHeader string, body any,
) *httptest.ResponseRecorder {
	var bodyReader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		bodyReader = bytes.NewReader(raw)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, url, bodyReader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	if tenantHeader != "" {
		req.Header.Set("X-Tenant-ID", tenantHeader)
	}
	rec := httptest.NewRecorder()
	h.engine.ServeHTTP(rec, req)
	return rec
}

func TestPlatformAPIKeyTenantKeyCRUDLifecycle(t *testing.T) {
	h := newPlatformAPIKeyTestHarness(t)

	// 1. Platform key (system_tenants_manage) creates a scoped tenant key.
	createRec := h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "42", map[string]any{
		"name":               "dsc-ws-42",
		"full_access":        false,
		"capabilities":       []string{"retrieve", "ingest", "manage_kbs"},
		"knowledge_base_ids": []string{"kb-42"},
	})
	require.Equal(t, http.StatusCreated, createRec.Code, createRec.Body.String())

	var createResp struct {
		Success bool                       `json:"success"`
		Data    tenantAPIKeyCreateResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(createRec.Body.Bytes(), &createResp))
	require.True(t, createResp.Success)
	require.NotZero(t, createResp.Data.ID)
	require.False(t, createResp.Data.FullAccess)
	require.NotEmpty(t, createResp.Data.Token)
	require.ElementsMatch(t, []string{"retrieve", "ingest", "manage_kbs"}, []string(createResp.Data.Capabilities))
	require.Equal(t, types.StringArray{"kb-42"}, createResp.Data.KnowledgeBaseIDs)

	// 2. Platform key (system_tenants_read) can GET /tenants/:id/api-keys.
	listRec := h.doAPIKeyRequest(http.MethodGet, "/api/v1/tenants/42/api-keys", h.readOnlyKey, "42", nil)
	require.Equal(t, http.StatusOK, listRec.Code, listRec.Body.String())

	// 3. Platform key (system_tenants_manage) updates the scoped key (omitting full_access).
	keyID := createResp.Data.ID
	putURL := "/api/v1/tenants/42/api-keys/" + jsonNumberString(keyID)
	updateRec := h.doAPIKeyRequest(http.MethodPut, putURL, h.manageKey, "42", map[string]any{
		"name":               "dsc-ws-42-v2",
		"capabilities":       []string{"retrieve", "ingest"},
		"knowledge_base_ids": []string{"kb-42"},
	})
	require.Equal(t, http.StatusOK, updateRec.Code, updateRec.Body.String())

	var updateResp struct {
		Success bool                 `json:"success"`
		Data    tenantAPIKeyResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(updateRec.Body.Bytes(), &updateResp))
	require.True(t, updateResp.Success)
	require.Equal(t, "dsc-ws-42-v2", updateResp.Data.Name)
	require.False(t, updateResp.Data.FullAccess)
	require.ElementsMatch(t, []string{"retrieve", "ingest"}, []string(updateResp.Data.Capabilities))

	// 4. Platform key (system_tenants_manage) deletes/revokes the scoped key.
	delRec := h.doAPIKeyRequest(http.MethodDelete, putURL, h.manageKey, "42", nil)
	require.Equal(t, http.StatusOK, delRec.Code, delRec.Body.String())
}

func TestPlatformAPIKeyTenantKeyPrivilegeEscalationRejected(t *testing.T) {
	h := newPlatformAPIKeyTestHarness(t)

	// Seed a scoped key to target in PUT tests.
	seedRec := h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "42", map[string]any{
		"name":         "seed-key",
		"capabilities": []string{"retrieve"},
	})
	require.Equal(t, http.StatusCreated, seedRec.Code, seedRec.Body.String())
	var seedResp struct {
		Data tenantAPIKeyCreateResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(seedRec.Body.Bytes(), &seedResp))
	putURL := "/api/v1/tenants/42/api-keys/" + jsonNumberString(seedResp.Data.ID)

	// Reject full_access=true on CreateAPIKey (403)
	rec := h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "42", map[string]any{
		"name":        "escalate-full",
		"full_access": true,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Reject full_access=true on UpdateAPIKey (403)
	rec = h.doAPIKeyRequest(http.MethodPut, putURL, h.manageKey, "42", map[string]any{
		"name":        "escalate-full",
		"full_access": true,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Reject system_* capabilities on CreateAPIKey (403)
	for _, capName := range []string{"system_tenants_manage", "system_settings_read", "SYSTEM_AUDIT_READ", "system_custom"} {
		rec = h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "42", map[string]any{
			"name":         "escalate-cap",
			"full_access":  false,
			"capabilities": []string{"retrieve", capName},
		})
		require.Equal(t, http.StatusForbidden, rec.Code, "cap=%s body=%s", capName, rec.Body.String())
	}

	// Reject system_* capabilities on UpdateAPIKey (403)
	for _, capName := range []string{"system_tenants_manage", "system_runtime_manage", "system_custom"} {
		rec = h.doAPIKeyRequest(http.MethodPut, putURL, h.manageKey, "42", map[string]any{
			"name":         "escalate-cap",
			"full_access":  false,
			"capabilities": []string{"retrieve", capName},
		})
		require.Equal(t, http.StatusForbidden, rec.Code, "cap=%s body=%s", capName, rec.Body.String())
	}

	// Reject empty capabilities on CreateAPIKey (400)
	rec = h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "42", map[string]any{
		"name":         "empty-caps",
		"full_access":  false,
		"capabilities": []string{},
	})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	// Reject empty capabilities when capabilities != nil on UpdateAPIKey (400)
	rec = h.doAPIKeyRequest(http.MethodPut, putURL, h.manageKey, "42", map[string]any{
		"name":         "empty-caps",
		"full_access":  false,
		"capabilities": []string{},
	})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

func TestPlatformAPIKeyTenantKeyAuthorizationBoundaries(t *testing.T) {
	h := newPlatformAPIKeyTestHarness(t)

	// Non-platform full-access tenant key must be denied (403) across all 4 endpoints.
	for _, tc := range []struct {
		method string
		url    string
		body   any
	}{
		{http.MethodGet, "/api/v1/tenants/42/api-keys", nil},
		{http.MethodPost, "/api/v1/tenants/42/api-keys", map[string]any{"name": "k", "capabilities": []string{"retrieve"}}},
		{http.MethodPut, "/api/v1/tenants/42/api-keys/1", map[string]any{"name": "k", "capabilities": []string{"retrieve"}}},
		{http.MethodDelete, "/api/v1/tenants/42/api-keys/1", nil},
	} {
		rec := h.doAPIKeyRequest(tc.method, tc.url, h.tenantFullKey, "42", tc.body)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s body=%s", tc.method, tc.url, rec.Body.String())
	}

	// Platform key with only system_tenants_read cannot POST/PUT/DELETE (403).
	for _, tc := range []struct {
		method string
		url    string
		body   any
	}{
		{http.MethodPost, "/api/v1/tenants/42/api-keys", map[string]any{"name": "k", "capabilities": []string{"retrieve"}}},
		{http.MethodPut, "/api/v1/tenants/42/api-keys/1", map[string]any{"name": "k", "capabilities": []string{"retrieve"}}},
		{http.MethodDelete, "/api/v1/tenants/42/api-keys/1", nil},
	} {
		rec := h.doAPIKeyRequest(tc.method, tc.url, h.readOnlyKey, "42", tc.body)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s body=%s", tc.method, tc.url, rec.Body.String())
	}

	// Platform key missing system_tenants_* capabilities cannot even GET (403).
	rec := h.doAPIKeyRequest(http.MethodGet, "/api/v1/tenants/42/api-keys", h.missingCapKey, "42", nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Platform key with mismatched X-Tenant-ID vs URL :id is rejected by PathTenantMatch (403).
	rec = h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "99", map[string]any{
		"name":         "k",
		"capabilities": []string{"retrieve"},
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Platform key without X-Tenant-ID is rejected (409 TENANT_REQUIRED).
	rec = h.doAPIKeyRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", h.manageKey, "", map[string]any{
		"name":         "k",
		"capabilities": []string{"retrieve"},
	})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	// JWT Owner retains ability to create and update full_access tenant keys.
	raw, _ := json.Marshal(map[string]any{"name": "jwt-full", "full_access": true})
	jwtReq := httptest.NewRequest(http.MethodPost, "/api/v1/tenants/42/api-keys", bytes.NewReader(raw))
	jwtReq.Header.Set("Content-Type", "application/json")
	jwtReq.Header.Set("Authorization", "Bearer "+h.ownerJWTToken)
	jwtRec := httptest.NewRecorder()
	h.engine.ServeHTTP(jwtRec, jwtReq)
	require.Equal(t, http.StatusCreated, jwtRec.Code, jwtRec.Body.String())
}

func jsonNumberString(id uint64) string {
	b, _ := json.Marshal(id)
	return string(b)
}
