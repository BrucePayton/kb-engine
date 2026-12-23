package types

import (
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	FeishuAuthorizationStatusActive         = "active"
	FeishuAuthorizationStatusReauthRequired = "reauth_required"
	FeishuAuthorizationStatusRevoked        = "revoked"

	FeishuOAuthAttemptPending    = "pending"
	FeishuOAuthAttemptAuthorized = "authorized"
	FeishuOAuthAttemptDenied     = "denied"
	FeishuOAuthAttemptExpired    = "expired"
)

// FeishuOAuthApp is the tenant-managed Feishu/Lark application used for
// delegated-user OAuth. Application-identity data sources continue to own their
// existing credentials.
type FeishuOAuthApp struct {
	ID        string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	TenantID  uint64    `json:"tenant_id" gorm:"not null;uniqueIndex:idx_feishu_oauth_apps_tenant_app"`
	Name      string    `json:"name" gorm:"type:varchar(255);not null"`
	Brand     string    `json:"brand" gorm:"type:varchar(16);not null;default:'feishu'"`
	AppID     string    `json:"app_id" gorm:"type:varchar(255);not null;uniqueIndex:idx_feishu_oauth_apps_tenant_app"`
	AppSecret string    `json:"-" gorm:"type:text;not null"`
	Enabled   bool      `json:"enabled" gorm:"not null;default:true"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (FeishuOAuthApp) TableName() string { return "feishu_oauth_apps" }

func (m *FeishuOAuthApp) BeforeCreate(*gorm.DB) error {
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	return encryptRequiredSecret(&m.AppSecret)
}

func (m *FeishuOAuthApp) BeforeSave(*gorm.DB) error {
	return encryptOptionalSecret(&m.AppSecret)
}

func (m *FeishuOAuthApp) AfterFind(*gorm.DB) error {
	plain, err := utils.DecryptStoredSecret(m.AppSecret)
	if err != nil {
		return err
	}
	m.AppSecret = plain
	return nil
}

// FeishuUserAuthorization binds one WeKnora user to the exact Feishu user
// subject that granted access. Tokens never live in DataSource.Config.
type FeishuUserAuthorization struct {
	ID                string     `json:"id" gorm:"type:varchar(36);primaryKey"`
	TenantID          uint64     `json:"tenant_id" gorm:"not null;index;uniqueIndex:idx_feishu_user_auth_subject"`
	UserID            string     `json:"user_id" gorm:"type:varchar(512);not null;index;uniqueIndex:idx_feishu_user_auth_subject"`
	OAuthAppID        string     `json:"oauth_app_id" gorm:"column:oauth_app_id;type:varchar(36);not null;index;uniqueIndex:idx_feishu_user_auth_subject"`
	OpenID            string     `json:"open_id" gorm:"type:varchar(255);not null;uniqueIndex:idx_feishu_user_auth_subject"`
	UserName          string     `json:"user_name" gorm:"type:varchar(255)"`
	AccessToken       string     `json:"-" gorm:"type:text;not null"`
	RefreshToken      string     `json:"-" gorm:"type:text"`
	GrantedScopes     string     `json:"granted_scopes" gorm:"type:text"`
	ExpiresAt         time.Time  `json:"expires_at"`
	RefreshExpiresAt  *time.Time `json:"refresh_expires_at,omitempty"`
	Status            string     `json:"status" gorm:"type:varchar(32);not null;default:'active';index"`
	RefreshLeaseID    string     `json:"-" gorm:"type:varchar(36)"`
	RefreshLeaseUntil *time.Time `json:"-"`
	LastVerifiedAt    *time.Time `json:"last_verified_at,omitempty"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

func (FeishuUserAuthorization) TableName() string { return "feishu_user_authorizations" }

func (m *FeishuUserAuthorization) BeforeCreate(*gorm.DB) error {
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.Status == "" {
		m.Status = FeishuAuthorizationStatusActive
	}
	if err := encryptRequiredSecret(&m.AccessToken); err != nil {
		return err
	}
	return encryptOptionalSecret(&m.RefreshToken)
}

func (m *FeishuUserAuthorization) BeforeSave(*gorm.DB) error {
	// Repository lease/status/revoke operations intentionally update only a
	// subset of columns through a zero-value model. Requiring AccessToken here
	// made those harmless updates fail with "required OAuth secret is empty".
	// Creation still enforces a token in BeforeCreate; full token writes encrypt
	// every non-empty secret here.
	if err := encryptOptionalSecret(&m.AccessToken); err != nil {
		return err
	}
	return encryptOptionalSecret(&m.RefreshToken)
}

func (m *FeishuUserAuthorization) AfterFind(*gorm.DB) error {
	var err error
	if m.AccessToken, err = utils.DecryptStoredSecret(m.AccessToken); err != nil {
		return err
	}
	if m.RefreshToken, err = utils.DecryptStoredSecret(m.RefreshToken); err != nil {
		return err
	}
	return nil
}

// FeishuOAuthAttempt is a short-lived Device Code flow owned by exactly one
// tenant/user pair. DeviceCode is sensitive and encrypted at rest; clients only
// receive the opaque attempt ID plus the official verification URL/user code.
type FeishuOAuthAttempt struct {
	ID              string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	TenantID        uint64    `json:"tenant_id" gorm:"not null;index"`
	UserID          string    `json:"user_id" gorm:"type:varchar(512);not null;index"`
	OAuthAppID      string    `json:"oauth_app_id" gorm:"column:oauth_app_id;type:varchar(36);not null;index"`
	DeviceCode      string    `json:"-" gorm:"type:text;not null"`
	UserCode        string    `json:"user_code" gorm:"type:varchar(128);not null"`
	VerificationURL string    `json:"verification_url" gorm:"type:text;not null"`
	RequestedScopes string    `json:"requested_scopes" gorm:"type:text;not null"`
	PollInterval    int       `json:"poll_interval" gorm:"not null;default:5"`
	Status          string    `json:"status" gorm:"type:varchar(32);not null;default:'pending';index"`
	ExpiresAt       time.Time `json:"expires_at" gorm:"not null;index"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (FeishuOAuthAttempt) TableName() string { return "feishu_oauth_attempts" }

func (m *FeishuOAuthAttempt) BeforeCreate(*gorm.DB) error {
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.Status == "" {
		m.Status = FeishuOAuthAttemptPending
	}
	return encryptRequiredSecret(&m.DeviceCode)
}

func (m *FeishuOAuthAttempt) BeforeSave(*gorm.DB) error {
	return encryptOptionalSecret(&m.DeviceCode)
}

func (m *FeishuOAuthAttempt) AfterFind(*gorm.DB) error {
	plain, err := utils.DecryptStoredSecret(m.DeviceCode)
	if err != nil {
		return err
	}
	m.DeviceCode = plain
	return nil
}

func encryptRequiredSecret(value *string) error {
	if value == nil || strings.TrimSpace(*value) == "" {
		return errors.New("required OAuth secret is empty")
	}
	if strings.HasPrefix(*value, utils.EncPrefix) {
		return nil
	}
	key := utils.GetAESKey()
	if key == nil {
		return errors.New("SYSTEM_AES_KEY must be configured before storing Feishu OAuth secrets")
	}
	encrypted, err := utils.EncryptAESGCM(*value, key)
	if err != nil {
		return err
	}
	*value = encrypted
	return nil
}

func encryptOptionalSecret(value *string) error {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil
	}
	return encryptRequiredSecret(value)
}
