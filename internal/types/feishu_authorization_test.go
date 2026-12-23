package types

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestFeishuOAuthSecretsRequireEncryptionKey(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&FeishuOAuthApp{}))

	err = db.Create(&FeishuOAuthApp{
		TenantID: 1, Name: "delegated app", Brand: "feishu", AppID: "cli_test", AppSecret: "secret",
	}).Error
	require.ErrorContains(t, err, "SYSTEM_AES_KEY")
}

func TestFeishuAuthorizationSecretsRoundTripEncrypted(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "12345678901234567890123456789012")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&FeishuOAuthApp{}, &FeishuUserAuthorization{}, &FeishuOAuthAttempt{}))

	app := &FeishuOAuthApp{
		TenantID: 1, Name: "delegated app", Brand: "feishu", AppID: "cli_test", AppSecret: "app-secret",
	}
	require.NoError(t, db.Create(app).Error)

	auth := &FeishuUserAuthorization{
		TenantID: 1, UserID: "user-1", OAuthAppID: app.ID, OpenID: "ou_test",
		AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, db.Create(auth).Error)

	var rawAccess, rawRefresh string
	require.NoError(t, db.Raw("SELECT access_token, refresh_token FROM feishu_user_authorizations WHERE id = ?", auth.ID).
		Row().Scan(&rawAccess, &rawRefresh))
	require.True(t, len(rawAccess) > len(utils.EncPrefix) && rawAccess[:len(utils.EncPrefix)] == utils.EncPrefix)
	require.True(t, len(rawRefresh) > len(utils.EncPrefix) && rawRefresh[:len(utils.EncPrefix)] == utils.EncPrefix)
	require.NotContains(t, rawAccess, "access-token")

	var loaded FeishuUserAuthorization
	require.NoError(t, db.First(&loaded, "id = ?", auth.ID).Error)
	require.Equal(t, "access-token", loaded.AccessToken)
	require.Equal(t, "refresh-token", loaded.RefreshToken)
}
