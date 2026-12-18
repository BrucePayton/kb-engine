package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	feishuCore "github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type fakeFeishuAuthRepo struct {
	app     *types.FeishuOAuthApp
	attempt *types.FeishuOAuthAttempt
	auth    *types.FeishuUserAuthorization
}

func (r *fakeFeishuAuthRepo) SaveApp(context.Context, *types.FeishuOAuthApp) error { return nil }
func (r *fakeFeishuAuthRepo) GetApp(_ context.Context, tenantID uint64, id string) (*types.FeishuOAuthApp, error) {
	if r.app != nil && r.app.TenantID == tenantID && r.app.ID == id {
		copy := *r.app
		return &copy, nil
	}
	return nil, nil
}
func (r *fakeFeishuAuthRepo) ListApps(context.Context, uint64) ([]*types.FeishuOAuthApp, error) {
	return nil, nil
}
func (r *fakeFeishuAuthRepo) CreateAttempt(_ context.Context, attempt *types.FeishuOAuthAttempt) error {
	if attempt.ID == "" {
		attempt.ID = uuid.NewString()
	}
	copy := *attempt
	r.attempt = &copy
	return nil
}
func (r *fakeFeishuAuthRepo) GetAttempt(_ context.Context, tenantID uint64, userID, id string) (*types.FeishuOAuthAttempt, error) {
	if r.attempt != nil && r.attempt.TenantID == tenantID && r.attempt.UserID == userID && r.attempt.ID == id {
		copy := *r.attempt
		return &copy, nil
	}
	return nil, nil
}
func (r *fakeFeishuAuthRepo) UpdateAttemptStatus(_ context.Context, _ uint64, _, _, status string) error {
	r.attempt.Status = status
	return nil
}
func (r *fakeFeishuAuthRepo) SaveAuthorization(_ context.Context, authorization *types.FeishuUserAuthorization) error {
	if authorization.ID == "" {
		authorization.ID = uuid.NewString()
	}
	copy := *authorization
	r.auth = &copy
	return nil
}
func (r *fakeFeishuAuthRepo) GetAuthorization(context.Context, uint64, string) (*types.FeishuUserAuthorization, error) {
	return r.auth, nil
}
func (r *fakeFeishuAuthRepo) ListAuthorizations(context.Context, uint64, string) ([]*types.FeishuUserAuthorization, error) {
	if r.auth == nil {
		return nil, nil
	}
	copy := *r.auth
	return []*types.FeishuUserAuthorization{&copy}, nil
}
func (r *fakeFeishuAuthRepo) FindActiveAuthorizationByOpenID(
	_ context.Context, tenantID uint64, oauthAppID, openID string,
) (*types.FeishuUserAuthorization, error) {
	if r.auth == nil || r.auth.TenantID != tenantID || r.auth.OAuthAppID != oauthAppID ||
		r.auth.OpenID != openID || r.auth.Status != types.FeishuAuthorizationStatusActive {
		return nil, nil
	}
	copy := *r.auth
	return &copy, nil
}
func (r *fakeFeishuAuthRepo) ListActiveAuthorizationsBySubject(context.Context, uint64, string, string) ([]*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *fakeFeishuAuthRepo) ListAuthorizationsDueForRefresh(context.Context, time.Time, time.Time, int) ([]*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *fakeFeishuAuthRepo) TouchAuthorization(context.Context, uint64, string, time.Time) error {
	return nil
}
func (r *fakeFeishuAuthRepo) TryAcquireRefreshLease(context.Context, uint64, string, string, time.Time) (bool, error) {
	return true, nil
}
func (r *fakeFeishuAuthRepo) ReleaseRefreshLease(context.Context, uint64, string, string) error {
	return nil
}
func (r *fakeFeishuAuthRepo) UpdateAuthorizationStatus(_ context.Context, _ uint64, _ string, status string) error {
	if r.auth != nil {
		r.auth.Status = status
	}
	return nil
}
func (r *fakeFeishuAuthRepo) RevokeAuthorization(context.Context, uint64, string, string, time.Time) error {
	return nil
}

func newTestFeishuAuthService(repo *fakeFeishuAuthRepo, serverURL string, now time.Time) *FeishuAuthorizationService {
	return &FeishuAuthorizationService{
		repo: repo, httpClient: http.DefaultClient, now: func() time.Time { return now },
		accountsBase: func(string) string { return serverURL }, openAPIBase: func(string) string { return serverURL },
	}
}

func TestFeishuDeviceFlowPersistsIdentityBoundAuthorization(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	repo := &fakeFeishuAuthRepo{app: &types.FeishuOAuthApp{
		ID: "app-row", TenantID: 7, Brand: "feishu", AppID: "cli_test", AppSecret: "secret", Enabled: true,
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth/v1/device_authorization":
			var body map[string]interface{}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "cli_test", body["client_id"])
			require.Equal(t, "secret", body["client_secret"])
			require.Contains(t, body["scope"], "wiki:space:retrieve")
			require.Contains(t, body["scope"], "offline_access")
			require.NotContains(t, body["scope"], "contact:user.department:readonly")
			_, _ = w.Write([]byte(`{"device_code":"device","user_code":"ABCD-EFGH","verification_uri_complete":"https://accounts.example/verify","expires_in":600,"interval":5}`))
		case "/oauth/v3/token":
			var body map[string]interface{}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "urn:ietf:params:oauth:grant-type:device_code", body["grant_type"])
			require.Equal(t, "device", body["device_code"])
			_, _ = w.Write([]byte(`{"access_token":"uat","refresh_token":"urt","expires_in":7200,"refresh_token_expires_in":604800,"scope":"` + feishuCore.DelegatedOAuthScopes + `"}`))
		case "/open-apis/authen/v1/user_info":
			require.Equal(t, "Bearer uat", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"name":"Alice","open_id":"ou_alice"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	service := newTestFeishuAuthService(repo, server.URL, now)
	started, err := service.StartDeviceAuthorization(context.Background(), 7, "user-1", "app-row", feishuCore.DelegatedAuthorizationPurposeDataSource)
	require.NoError(t, err)
	require.Equal(t, "https://accounts.example/verify", started.VerificationURL)

	status, err := service.PollDeviceAuthorization(context.Background(), 7, "user-1", started.AttemptID)
	require.NoError(t, err)
	require.Equal(t, types.FeishuOAuthAttemptAuthorized, status.Status)
	require.NotEmpty(t, status.AuthorizationID)
	require.Equal(t, "ou_alice", status.OpenID)
	require.Equal(t, "user-1", repo.auth.UserID)
	require.Equal(t, "uat", repo.auth.AccessToken)
	require.Equal(t, "urt", repo.auth.RefreshToken)
	require.Equal(t, types.FeishuAuthorizationStatusActive, repo.auth.Status)
}

func TestFeishuDeviceFlowRejectsTokenWithoutRefreshToken(t *testing.T) {
	now := time.Now().UTC()
	repo := &fakeFeishuAuthRepo{
		app: &types.FeishuOAuthApp{ID: "app-row", TenantID: 7, Brand: "feishu", AppID: "cli_test", AppSecret: "secret", Enabled: true},
		attempt: &types.FeishuOAuthAttempt{
			ID: "attempt", TenantID: 7, UserID: "user-1", OAuthAppID: "app-row", DeviceCode: "device",
			RequestedScopes: feishuCore.DelegatedOAuthScopes, Status: types.FeishuOAuthAttemptPending, ExpiresAt: now.Add(time.Minute),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"uat","expires_in":7200,"scope":"` + feishuCore.DelegatedOAuthScopes + `"}`))
	}))
	defer server.Close()

	service := newTestFeishuAuthService(repo, server.URL, now)
	_, err := service.PollDeviceAuthorization(context.Background(), 7, "user-1", "attempt")
	require.ErrorContains(t, err, "did not issue a refresh token")
	require.Nil(t, repo.auth)
}

func TestListFeishuAuthorizationsMarksExpiredUnrefreshableGrant(t *testing.T) {
	now := time.Date(2026, 8, 26, 1, 0, 0, 0, time.UTC)
	repo := &fakeFeishuAuthRepo{auth: &types.FeishuUserAuthorization{
		ID: "auth-1", TenantID: 7, UserID: "user-1", OAuthAppID: "app-row",
		Status: types.FeishuAuthorizationStatusActive, GrantedScopes: feishuCore.DelegatedUserScopes,
		AccessToken: "expired", ExpiresAt: now.Add(-time.Minute),
	}}
	service := newTestFeishuAuthService(repo, "", now)

	items, err := service.ListAuthorizations(context.Background(), 7, "user-1")
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, types.FeishuAuthorizationStatusReauthRequired, items[0].Status)
	require.Equal(t, types.FeishuAuthorizationStatusReauthRequired, repo.auth.Status)
}

func TestFeishuDeviceFlowRejectsIncompleteScopeToken(t *testing.T) {
	now := time.Now().UTC()
	repo := &fakeFeishuAuthRepo{
		app: &types.FeishuOAuthApp{ID: "app-row", TenantID: 7, Brand: "feishu", AppID: "cli_test", AppSecret: "secret", Enabled: true},
		attempt: &types.FeishuOAuthAttempt{
			ID: "attempt", TenantID: 7, UserID: "user-1", OAuthAppID: "app-row", DeviceCode: "device",
			RequestedScopes: feishuCore.DelegatedUserScopes, Status: types.FeishuOAuthAttemptPending, ExpiresAt: now.Add(time.Minute),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"uat","refresh_token":"urt","expires_in":7200,"scope":"auth:user.id:read offline_access"}`))
	}))
	defer server.Close()

	service := newTestFeishuAuthService(repo, server.URL, now)
	_, err := service.PollDeviceAuthorization(context.Background(), 7, "user-1", "attempt")
	require.ErrorContains(t, err, "incomplete user token")
	require.ErrorContains(t, err, "wiki:space:retrieve")
	require.Nil(t, repo.auth)
	require.True(t, strings.Contains(err.Error(), "offline_access"))
}
