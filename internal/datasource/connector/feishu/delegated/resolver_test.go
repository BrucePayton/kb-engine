package delegated

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type resolverRepo struct {
	app       *types.FeishuOAuthApp
	auth      *types.FeishuUserAuthorization
	leaseID   string
	saveCount int
}

func (r *resolverRepo) SaveApp(context.Context, *types.FeishuOAuthApp) error { return nil }
func (r *resolverRepo) GetApp(_ context.Context, tenantID uint64, id string) (*types.FeishuOAuthApp, error) {
	if r.app == nil || r.app.TenantID != tenantID || r.app.ID != id {
		return nil, nil
	}
	copy := *r.app
	return &copy, nil
}
func (r *resolverRepo) ListApps(context.Context, uint64) ([]*types.FeishuOAuthApp, error) {
	return nil, nil
}
func (r *resolverRepo) CreateAttempt(context.Context, *types.FeishuOAuthAttempt) error { return nil }
func (r *resolverRepo) GetAttempt(context.Context, uint64, string, string) (*types.FeishuOAuthAttempt, error) {
	return nil, nil
}
func (r *resolverRepo) UpdateAttemptStatus(context.Context, uint64, string, string, string) error {
	return nil
}
func (r *resolverRepo) SaveAuthorization(_ context.Context, authorization *types.FeishuUserAuthorization) error {
	copy := *authorization
	r.auth = &copy
	r.saveCount++
	return nil
}
func (r *resolverRepo) GetAuthorization(_ context.Context, tenantID uint64, id string) (*types.FeishuUserAuthorization, error) {
	if r.auth == nil || r.auth.TenantID != tenantID || r.auth.ID != id {
		return nil, nil
	}
	copy := *r.auth
	return &copy, nil
}
func (r *resolverRepo) ListAuthorizations(context.Context, uint64, string) ([]*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *resolverRepo) FindActiveAuthorizationByOpenID(
	context.Context, uint64, string, string,
) (*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *resolverRepo) ListActiveAuthorizationsBySubject(context.Context, uint64, string, string) ([]*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *resolverRepo) ListAuthorizationsDueForRefresh(context.Context, time.Time, time.Time, int) ([]*types.FeishuUserAuthorization, error) {
	return nil, nil
}
func (r *resolverRepo) TouchAuthorization(_ context.Context, tenantID uint64, id string, verifiedAt time.Time) error {
	if r.auth != nil && r.auth.TenantID == tenantID && r.auth.ID == id {
		r.auth.LastVerifiedAt = &verifiedAt
	}
	return nil
}
func (r *resolverRepo) TryAcquireRefreshLease(_ context.Context, tenantID uint64, id, leaseID string, _ time.Time) (bool, error) {
	if r.auth == nil || r.auth.TenantID != tenantID || r.auth.ID != id || r.leaseID != "" {
		return false, nil
	}
	r.leaseID = leaseID
	return true, nil
}
func (r *resolverRepo) ReleaseRefreshLease(_ context.Context, _ uint64, _ string, leaseID string) error {
	if r.leaseID == leaseID {
		r.leaseID = ""
	}
	return nil
}
func (r *resolverRepo) UpdateAuthorizationStatus(_ context.Context, tenantID uint64, id, status string) error {
	if r.auth != nil && r.auth.TenantID == tenantID && r.auth.ID == id {
		r.auth.Status = status
	}
	return nil
}
func (r *resolverRepo) RevokeAuthorization(context.Context, uint64, string, string, time.Time) error {
	return nil
}

func TestResolverReturnsFreshUserTokenWithoutRefresh(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	repo := &resolverRepo{auth: &types.FeishuUserAuthorization{
		ID: "auth-1", TenantID: 7, Status: types.FeishuAuthorizationStatusActive,
		AccessToken: "fresh-user-token", GrantedScopes: core.DelegatedUserScopes, ExpiresAt: now.Add(time.Hour),
	}}
	resolver := &Resolver{repo: repo, now: func() time.Time { return now }}
	provider, err := resolver.ResolveAccessTokenProvider(context.Background(), 7, "auth-1")
	require.NoError(t, err)
	token, err := provider.AccessToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, "fresh-user-token", token)
	require.Zero(t, repo.saveCount)
}

func TestResolverRejectsAnotherUsersAuthorizationForInteractiveRequest(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	repo := &resolverRepo{auth: &types.FeishuUserAuthorization{
		ID: "auth-1", TenantID: 7, UserID: "owner-user", Status: types.FeishuAuthorizationStatusActive,
		AccessToken: "fresh-user-token", GrantedScopes: core.DelegatedUserScopes, ExpiresAt: now.Add(time.Hour),
	}}
	resolver := &Resolver{repo: repo, now: func() time.Time { return now }}
	ctx := context.WithValue(context.Background(), types.UserIDContextKey, "other-user")
	provider, err := resolver.ResolveAccessTokenProvider(ctx, 7, "auth-1")
	require.NoError(t, err)
	_, err = provider.AccessToken(ctx)
	require.ErrorContains(t, err, "not found for the current user")
}

func TestResolverAllowsConfiguredAuthorizationForBackgroundSync(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	repo := &resolverRepo{auth: &types.FeishuUserAuthorization{
		ID: "auth-1", TenantID: 7, UserID: "owner-user", Status: types.FeishuAuthorizationStatusActive,
		AccessToken: "fresh-user-token", GrantedScopes: core.DelegatedUserScopes, ExpiresAt: now.Add(time.Hour),
	}}
	resolver := &Resolver{repo: repo, now: func() time.Time { return now }}
	ctx := context.WithValue(context.Background(), types.UserIDContextKey, "system-7")
	provider, err := resolver.ResolveAccessTokenProvider(ctx, 7, "auth-1")
	require.NoError(t, err)
	token, err := provider.AccessToken(ctx)
	require.NoError(t, err)
	require.Equal(t, "fresh-user-token", token)
}

func TestResolverRefreshesAndRotatesUserToken(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "/oauth/v3/token", req.URL.Path)
		var body map[string]string
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		require.Equal(t, "refresh_token", body["grant_type"])
		require.Equal(t, "old-refresh", body["refresh_token"])
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "new-user-token", "refresh_token": "new-refresh",
			"expires_in": 7200, "refresh_token_expires_in": 2592000,
			"scope": core.DelegatedUserScopes + " offline_access",
		})
	}))
	defer server.Close()
	repo := &resolverRepo{
		app: &types.FeishuOAuthApp{ID: "app-1", TenantID: 7, AppID: "cli_test", AppSecret: "secret"},
		auth: &types.FeishuUserAuthorization{
			ID: "auth-1", TenantID: 7, OAuthAppID: "app-1", Status: types.FeishuAuthorizationStatusActive,
			AccessToken: "old-user-token", RefreshToken: "old-refresh", GrantedScopes: core.DelegatedUserScopes,
			ExpiresAt: now.Add(time.Minute),
		},
	}
	resolver := &Resolver{
		repo: repo, httpClient: server.Client(), now: func() time.Time { return now },
		accounts: func(string) string { return server.URL },
	}
	provider, err := resolver.ResolveAccessTokenProvider(context.Background(), 7, "auth-1")
	require.NoError(t, err)
	token, err := provider.AccessToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, "new-user-token", token)
	require.Equal(t, "new-refresh", repo.auth.RefreshToken)
	require.Contains(t, repo.auth.GrantedScopes, "offline_access")
	require.Equal(t, 1, repo.saveCount)
}

func TestResolverRenewsRefreshTokenBeforeItExpires(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "new-user-token", "refresh_token": "new-refresh",
			"expires_in": 7200, "refresh_token_expires_in": 604800,
			"scope": core.DelegatedUserScopes,
		})
	}))
	defer server.Close()
	refreshExpiry := now.Add(12 * time.Hour)
	repo := &resolverRepo{
		app: &types.FeishuOAuthApp{ID: "app-1", TenantID: 7, AppID: "cli_test", AppSecret: "secret"},
		auth: &types.FeishuUserAuthorization{
			ID: "auth-1", TenantID: 7, OAuthAppID: "app-1", Status: types.FeishuAuthorizationStatusActive,
			AccessToken: "still-fresh", RefreshToken: "old-refresh", GrantedScopes: core.DelegatedUserScopes,
			ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: &refreshExpiry,
		},
	}
	resolver := &Resolver{repo: repo, httpClient: server.Client(), now: func() time.Time { return now }, accounts: func(string) string { return server.URL }}
	provider, err := resolver.ResolveAccessTokenProvider(context.Background(), 7, "auth-1")
	require.NoError(t, err)
	token, err := provider.AccessToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, "new-user-token", token)
	require.Equal(t, "new-refresh", repo.auth.RefreshToken)
}

func TestResolverInvalidGrantRequiresReauthorization(t *testing.T) {
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid_grant", "error_description": "refresh token expired",
		})
	}))
	defer server.Close()
	repo := &resolverRepo{
		app: &types.FeishuOAuthApp{ID: "app-1", TenantID: 7, AppID: "cli_test", AppSecret: "secret"},
		auth: &types.FeishuUserAuthorization{
			ID: "auth-1", TenantID: 7, OAuthAppID: "app-1", Status: types.FeishuAuthorizationStatusActive,
			AccessToken: "expired", RefreshToken: "expired-refresh", GrantedScopes: core.DelegatedUserScopes,
			ExpiresAt: now.Add(-time.Minute),
		},
	}
	resolver := &Resolver{
		repo: repo, httpClient: server.Client(), now: func() time.Time { return now },
		accounts: func(string) string { return server.URL },
	}
	provider, err := resolver.ResolveAccessTokenProvider(context.Background(), 7, "auth-1")
	require.NoError(t, err)
	_, err = provider.AccessToken(context.Background())
	require.ErrorContains(t, err, "requires re-authorization")
	require.Equal(t, types.FeishuAuthorizationStatusReauthRequired, repo.auth.Status)
}
