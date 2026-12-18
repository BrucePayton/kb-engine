package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestFeishuAuthorizationUpsertsReturnCanonicalIDsAndEncryptSecrets(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "12345678901234567890123456789012")
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared&_foreign_keys=on"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&types.FeishuOAuthApp{}, &types.FeishuUserAuthorization{}, &types.FeishuOAuthAttempt{},
	))
	repo := NewFeishuAuthorizationRepository(db)
	ctx := context.Background()

	app := &types.FeishuOAuthApp{
		TenantID: 9, Name: "first", Brand: "feishu", AppID: "cli_test", AppSecret: "secret-1", Enabled: true,
	}
	require.NoError(t, repo.SaveApp(ctx, app))
	canonicalAppID := app.ID
	require.NotEmpty(t, canonicalAppID)
	updatedApp := &types.FeishuOAuthApp{
		TenantID: 9, Name: "updated", Brand: "feishu", AppID: "cli_test", AppSecret: "secret-2", Enabled: true,
	}
	require.NoError(t, repo.SaveApp(ctx, updatedApp))
	require.Equal(t, canonicalAppID, updatedApp.ID)
	require.Equal(t, "secret-2", updatedApp.AppSecret)

	now := time.Now().UTC()
	auth := &types.FeishuUserAuthorization{
		TenantID: 9, UserID: "user-1", OAuthAppID: canonicalAppID, OpenID: "ou_test",
		AccessToken: "token-1", RefreshToken: "refresh-1", ExpiresAt: now.Add(time.Hour),
		Status: types.FeishuAuthorizationStatusActive,
	}
	require.NoError(t, repo.SaveAuthorization(ctx, auth))
	canonicalAuthorizationID := auth.ID
	updatedAuth := &types.FeishuUserAuthorization{
		TenantID: 9, UserID: "user-1", OAuthAppID: canonicalAppID, OpenID: "ou_test",
		AccessToken: "token-2", RefreshToken: "refresh-2", ExpiresAt: now.Add(2 * time.Hour),
		Status: types.FeishuAuthorizationStatusActive,
	}
	require.NoError(t, repo.SaveAuthorization(ctx, updatedAuth))
	require.Equal(t, canonicalAuthorizationID, updatedAuth.ID)
	require.Equal(t, "token-2", updatedAuth.AccessToken)

	var rawAppSecret, rawAccessToken string
	require.NoError(t, db.Raw("SELECT app_secret FROM feishu_oauth_apps WHERE id = ?", canonicalAppID).Row().Scan(&rawAppSecret))
	require.NoError(t, db.Raw("SELECT access_token FROM feishu_user_authorizations WHERE id = ?", canonicalAuthorizationID).Row().Scan(&rawAccessToken))
	require.True(t, len(rawAppSecret) > len(utils.EncPrefix) && rawAppSecret[:len(utils.EncPrefix)] == utils.EncPrefix)
	require.True(t, len(rawAccessToken) > len(utils.EncPrefix) && rawAccessToken[:len(utils.EncPrefix)] == utils.EncPrefix)
}

func TestFeishuAuthorizationPartialUpdatesDoNotRequireTokenFields(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "12345678901234567890123456789012")
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared&_foreign_keys=on"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&types.FeishuOAuthApp{}, &types.FeishuUserAuthorization{}, &types.FeishuOAuthAttempt{},
	))
	repo := NewFeishuAuthorizationRepository(db)
	ctx := context.Background()
	app := &types.FeishuOAuthApp{
		TenantID: 9, Name: "delegated app", Brand: "feishu", AppID: "cli_partial", AppSecret: "secret", Enabled: true,
	}
	require.NoError(t, repo.SaveApp(ctx, app))
	auth := &types.FeishuUserAuthorization{
		TenantID: 9, UserID: "user-1", OAuthAppID: app.ID, OpenID: "ou_partial",
		AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Minute),
		Status: types.FeishuAuthorizationStatusActive,
	}
	require.NoError(t, repo.SaveAuthorization(ctx, auth))

	acquired, err := repo.TryAcquireRefreshLease(ctx, 9, auth.ID, "lease-1", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, repo.ReleaseRefreshLease(ctx, 9, auth.ID, "lease-1"))
	require.NoError(t, repo.UpdateAuthorizationStatus(ctx, 9, auth.ID, types.FeishuAuthorizationStatusReauthRequired))

	loaded, err := repo.GetAuthorization(ctx, 9, auth.ID)
	require.NoError(t, err)
	require.Equal(t, "access", loaded.AccessToken)
	require.Equal(t, "refresh", loaded.RefreshToken)
	require.Equal(t, types.FeishuAuthorizationStatusReauthRequired, loaded.Status)
}

func TestFindActiveAuthorizationByOpenIDUsesExactTenantAndApp(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "12345678901234567890123456789012")
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared&_foreign_keys=on"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.FeishuUserAuthorization{}))
	repo := NewFeishuAuthorizationRepository(db)
	ctx := context.Background()
	active := &types.FeishuUserAuthorization{
		TenantID: 9, UserID: "web-user", OAuthAppID: "app-1", OpenID: "ou_same",
		AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour),
		Status: types.FeishuAuthorizationStatusActive,
	}
	require.NoError(t, repo.SaveAuthorization(ctx, active))

	got, err := repo.FindActiveAuthorizationByOpenID(ctx, 9, "app-1", "ou_same")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, active.ID, got.ID)

	got, err = repo.FindActiveAuthorizationByOpenID(ctx, 9, "app-2", "ou_same")
	require.NoError(t, err)
	require.Nil(t, got)
	got, err = repo.FindActiveAuthorizationByOpenID(ctx, 10, "app-1", "ou_same")
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestFeishuAuthorizationSubjectReuseAndRefreshSelection(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "12345678901234567890123456789012")
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.FeishuUserAuthorization{}))
	repo := NewFeishuAuthorizationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	refreshSoon := now.Add(12 * time.Hour)
	refreshLater := now.Add(72 * time.Hour)
	rows := []*types.FeishuUserAuthorization{
		{TenantID: 9, UserID: "web-user", OAuthAppID: "app", OpenID: "ou_same", AccessToken: "a1", RefreshToken: "r1", GrantedScopes: "scope", ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: &refreshSoon, Status: types.FeishuAuthorizationStatusActive, LastVerifiedAt: ptrTime(now.Add(-time.Hour))},
		{TenantID: 9, UserID: "im-user", OAuthAppID: "app", OpenID: "ou_same", AccessToken: "a2", RefreshToken: "r2", GrantedScopes: "scope", ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: &refreshLater, Status: types.FeishuAuthorizationStatusActive, LastVerifiedAt: ptrTime(now.Add(-2 * time.Hour))},
		{TenantID: 9, UserID: "old-user", OAuthAppID: "app", OpenID: "ou_old", AccessToken: "a3", RefreshToken: "r3", GrantedScopes: "scope", ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: &refreshSoon, Status: types.FeishuAuthorizationStatusActive, LastVerifiedAt: ptrTime(now.Add(-60 * 24 * time.Hour))},
	}
	for _, row := range rows {
		require.NoError(t, repo.SaveAuthorization(ctx, row))
	}

	shared, err := repo.ListActiveAuthorizationsBySubject(ctx, 9, "app", "ou_same")
	require.NoError(t, err)
	require.Len(t, shared, 2)

	due, err := repo.ListAuthorizationsDueForRefresh(ctx, now.Add(-30*24*time.Hour), now.Add(24*time.Hour), 10)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "web-user", due[0].UserID)

	touchedAt := now.Add(time.Hour)
	require.NoError(t, repo.TouchAuthorization(ctx, 9, rows[0].ID, touchedAt))
	loaded, err := repo.GetAuthorization(ctx, 9, rows[0].ID)
	require.NoError(t, err)
	require.WithinDuration(t, touchedAt, *loaded.LastVerifiedAt, time.Second)
}

func ptrTime(value time.Time) *time.Time { return &value }
