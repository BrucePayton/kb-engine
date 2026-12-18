package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type handlerPolicyKnowledgeStub struct {
	interfaces.KnowledgeService
	doc    *types.Knowledge
	status *service.KnowledgeRetrievalPolicyStatus
}

func (s *handlerPolicyKnowledgeStub) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return s.doc, nil
}

func (s *handlerPolicyKnowledgeStub) GetRetrievalPolicy(context.Context, string) (*service.KnowledgeRetrievalPolicyStatus, error) {
	return s.status, nil
}

func (s *handlerPolicyKnowledgeStub) ApplyRetrievalPolicy(
	_ context.Context, _ string, input *types.KnowledgeRetrievalPolicy,
) (*service.KnowledgeRetrievalPolicyStatus, error) {
	s.status = &service.KnowledgeRetrievalPolicyStatus{
		KnowledgeID:     s.doc.ID,
		KnowledgeBaseID: s.doc.KnowledgeBaseID,
		EnableStatus:    "disabled",
		ParseStatus:     types.ParseStatusCompleted,
		WindowState:     "disabled",
		RetrievableNow:  false,
		Policy:          input,
	}
	return s.status, nil
}

type handlerACLKBStub struct {
	interfaces.KnowledgeBaseService
	kb  *types.KnowledgeBase
	acl *types.KnowledgeBaseMemberACL
}

func (s *handlerACLKBStub) GetKnowledgeBaseByIDOnly(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *handlerACLKBStub) GetKnowledgeBaseACL(context.Context, string) (*types.KnowledgeBaseMemberACL, error) {
	return s.acl, nil
}

func (s *handlerACLKBStub) UpdateKnowledgeBaseACL(_ context.Context, _ string, input *types.KnowledgeBaseMemberACL) (*types.KnowledgeBaseMemberACL, error) {
	s.acl = input
	return input, nil
}

type handlerFeishuOAuthStub struct {
	apps           []*types.FeishuOAuthApp
	authorizations []*types.FeishuUserAuthorization
	revokedID      string
}

func (s *handlerFeishuOAuthStub) SaveApp(_ context.Context, tenantID uint64, app *types.FeishuOAuthApp) error {
	app.ID = "oauth-app-1"
	app.TenantID = tenantID
	app.Enabled = true
	s.apps = append(s.apps, app)
	return nil
}

func (s *handlerFeishuOAuthStub) ListApps(context.Context, uint64) ([]*types.FeishuOAuthApp, error) {
	return s.apps, nil
}

func (s *handlerFeishuOAuthStub) StartDeviceAuthorization(context.Context, uint64, string, string, string) (*interfaces.FeishuDeviceAuthorizationResult, error) {
	return &interfaces.FeishuDeviceAuthorizationResult{
		AttemptID:       "flow-123",
		UserCode:        "ABCD-1234",
		VerificationURL: "https://accounts.feishu.cn/verify",
		ExpiresAt:       time.Now().UTC().Add(10 * time.Minute),
		PollInterval:    5,
	}, nil
}

func (s *handlerFeishuOAuthStub) PollDeviceAuthorization(_ context.Context, _ uint64, _, attemptID string) (*interfaces.FeishuDeviceAuthorizationStatus, error) {
	return &interfaces.FeishuDeviceAuthorizationStatus{
		Status:          types.FeishuOAuthAttemptAuthorized,
		AuthorizationID: "auth-" + attemptID,
		OpenID:          "ou_123",
	}, nil
}

func (s *handlerFeishuOAuthStub) ListAuthorizations(context.Context, uint64, string) ([]*types.FeishuUserAuthorization, error) {
	return s.authorizations, nil
}

func (s *handlerFeishuOAuthStub) RevokeAuthorization(_ context.Context, _ uint64, _, id string) error {
	s.revokedID = id
	return nil
}

func TestRetrievalPolicyAndKBAclAndFeishuOAuthHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, CreatorID: "user-1"}
	doc := &types.Knowledge{ID: "doc-1", TenantID: 7, KnowledgeBaseID: "kb-1"}
	kgStub := &handlerPolicyKnowledgeStub{
		doc: doc,
		status: &service.KnowledgeRetrievalPolicyStatus{
			KnowledgeID: "doc-1", KnowledgeBaseID: "kb-1",
			EnableStatus: "enabled", WindowState: "active", RetrievableNow: true,
		},
	}
	kbStub := &handlerACLKBStub{
		kb:  kb,
		acl: &types.KnowledgeBaseMemberACL{Restricted: false, OwnerID: "user-1"},
	}
	feishuStub := &handlerFeishuOAuthStub{
		authorizations: []*types.FeishuUserAuthorization{{ID: "auth-1", TenantID: 7, UserID: "user-1", Status: "active"}},
	}

	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.Use(func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Set(types.UserIDContextKey.String(), "user-1")
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, "user-1")
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})

	kh := &KnowledgeHandler{kgService: kgStub, kbService: kbStub}
	kbh := &KnowledgeBaseHandler{service: kbStub}
	fh := NewFeishuAuthorizationHandler(feishuStub)

	r.GET("/api/v1/knowledge/:id/retrieval-policy", kh.GetRetrievalPolicy)
	r.PUT("/api/v1/knowledge/:id/retrieval-policy", kh.ApplyRetrievalPolicy)
	r.GET("/api/v1/knowledge-bases/:id/acl", kbh.GetKnowledgeBaseACL)
	r.PUT("/api/v1/knowledge-bases/:id/acl", kbh.UpdateKnowledgeBaseACL)
	r.GET("/api/v1/feishu-oauth/apps", fh.ListApps)
	r.POST("/api/v1/feishu-oauth/apps", fh.CreateApp)
	r.POST("/api/v1/feishu-oauth/device", fh.StartDevice)
	r.POST("/api/v1/feishu-oauth/device/start", fh.StartDevice)
	r.GET("/api/v1/feishu-oauth/device/:attempt_id", fh.PollDevice)
	r.GET("/api/v1/feishu-oauth/authorizations", fh.ListAuthorizations)
	r.DELETE("/api/v1/feishu-oauth/authorizations/:id", fh.Revoke)

	// 1. Retrieval policy GET & PUT
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/knowledge/doc-1/retrieval-policy", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"retrievable_now":true`)

	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/knowledge/doc-1/retrieval-policy", strings.NewReader(`{"enabled":false,"policy_key":"p1"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"retrievable_now":false`)

	// 2. KB ACL GET & PUT
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/knowledge-bases/kb-1/acl", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"restricted":false`)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/knowledge-bases/kb-1/acl", strings.NewReader(`{"restricted":true,"owner_id":"user-1","member_ids":["user-2"]}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"restricted":true`)

	// 3. Feishu OAuth apps, device flow (/device and /device/start), authorizations, revoke
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/feishu-oauth/apps", strings.NewReader(`{"name":"App","app_id":"cli_1","app_secret":"sec"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/feishu-oauth/apps", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"cli_1"`)

	for _, startPath := range []string{"/api/v1/feishu-oauth/device", "/api/v1/feishu-oauth/device/start"} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, startPath, strings.NewReader(`{"oauth_app_id":"oauth-app-1"}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"flow-123"`)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/feishu-oauth/device/flow-123", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"auth-flow-123"`)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/feishu-oauth/authorizations", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"auth-1"`)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/feishu-oauth/authorizations/auth-1", nil))
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Equal(t, "auth-1", feishuStub.revokedID)
}
