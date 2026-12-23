package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testTokenProvider func(context.Context) (string, error)

func (p testTokenProvider) AccessToken(ctx context.Context) (string, error) { return p(ctx) }

func TestParseFeishuConfigAuthorizationModes(t *testing.T) {
	t.Run("legacy config defaults to application", func(t *testing.T) {
		cfg, err := ParseFeishuConfig(&types.DataSourceConfig{
			Credentials: map[string]interface{}{"app_id": "app", "app_secret": "secret"},
		}, RegionFeishu)
		require.NoError(t, err)
		require.Equal(t, AuthorizationModeApplication, cfg.AuthorizationMode)
	})

	t.Run("delegated mode requires user token even when app credentials exist", func(t *testing.T) {
		_, err := ParseFeishuConfig(&types.DataSourceConfig{
			Credentials: map[string]interface{}{"app_id": "app", "app_secret": "secret"},
			Settings:    map[string]interface{}{"auth_mode": "user_delegated"},
		}, RegionFeishu)
		require.ErrorContains(t, err, "authorization_id is required")
	})

	t.Run("delegated mode does not require application credentials", func(t *testing.T) {
		cfg, err := ParseFeishuConfig(&types.DataSourceConfig{
			Credentials: map[string]interface{}{"user_access_token": "user-token"},
			Settings:    map[string]interface{}{"auth_mode": "user_delegated"},
		}, RegionFeishu)
		require.NoError(t, err)
		require.Equal(t, AuthorizationModeUserDelegated, cfg.AuthorizationMode)
	})
}

func TestDelegatedClientNeverRequestsTenantToken(t *testing.T) {
	var tenantTokenCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			tenantTokenCalls.Add(1)
			http.Error(w, "tenant token must not be requested", http.StatusInternalServerError)
			return
		}
		require.Equal(t, "Bearer delegated-user-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer server.Close()

	client := NewClient(&Config{
		AuthorizationMode: AuthorizationModeUserDelegated,
		UserAccessToken:   "delegated-user-token",
		BaseURL:           server.URL,
	})
	require.NoError(t, client.DoRequest(context.Background(), http.MethodGet, "/open-apis/test", nil, nil))
	require.Zero(t, tenantTokenCalls.Load())
}

func TestExternalTokenProviderFailureDoesNotFallBack(t *testing.T) {
	var tenantTokenCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantTokenCalls.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer server.Close()

	want := errors.New("reauthorization required")
	client := NewClientWithTokenProvider(&Config{
		AuthorizationMode: AuthorizationModeApplication,
		AppID:             "app",
		AppSecret:         "secret",
		BaseURL:           server.URL,
	}, testTokenProvider(func(context.Context) (string, error) { return "", want }))

	err := client.DoRequest(context.Background(), http.MethodGet, "/open-apis/test", nil, nil)
	require.ErrorIs(t, err, want)
	require.Zero(t, tenantTokenCalls.Load())
}
