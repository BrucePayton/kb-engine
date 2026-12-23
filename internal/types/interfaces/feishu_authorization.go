package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type FeishuDeviceAuthorizationResult struct {
	AttemptID       string    `json:"attempt_id"`
	UserCode        string    `json:"user_code"`
	VerificationURL string    `json:"verification_url"`
	ExpiresAt       time.Time `json:"expires_at"`
	PollInterval    int       `json:"poll_interval"`
}

type FeishuDeviceAuthorizationStatus struct {
	Status          string     `json:"status"`
	AuthorizationID string     `json:"authorization_id,omitempty"`
	UserName        string     `json:"user_name,omitempty"`
	OpenID          string     `json:"open_id,omitempty"`
	GrantedScopes   []string   `json:"granted_scopes,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
}

type FeishuAuthorizationService interface {
	SaveApp(ctx context.Context, tenantID uint64, app *types.FeishuOAuthApp) error
	ListApps(ctx context.Context, tenantID uint64) ([]*types.FeishuOAuthApp, error)
	StartDeviceAuthorization(ctx context.Context, tenantID uint64, userID, appID, purpose string) (*FeishuDeviceAuthorizationResult, error)
	PollDeviceAuthorization(ctx context.Context, tenantID uint64, userID, attemptID string) (*FeishuDeviceAuthorizationStatus, error)
	ListAuthorizations(ctx context.Context, tenantID uint64, userID string) ([]*types.FeishuUserAuthorization, error)
	RevokeAuthorization(ctx context.Context, tenantID uint64, userID, id string) error
}

type FeishuAuthorizationRepository interface {
	SaveApp(ctx context.Context, app *types.FeishuOAuthApp) error
	GetApp(ctx context.Context, tenantID uint64, id string) (*types.FeishuOAuthApp, error)
	ListApps(ctx context.Context, tenantID uint64) ([]*types.FeishuOAuthApp, error)

	CreateAttempt(ctx context.Context, attempt *types.FeishuOAuthAttempt) error
	GetAttempt(ctx context.Context, tenantID uint64, userID, id string) (*types.FeishuOAuthAttempt, error)
	UpdateAttemptStatus(ctx context.Context, tenantID uint64, userID, id, status string) error

	SaveAuthorization(ctx context.Context, authorization *types.FeishuUserAuthorization) error
	GetAuthorization(ctx context.Context, tenantID uint64, id string) (*types.FeishuUserAuthorization, error)
	ListAuthorizations(ctx context.Context, tenantID uint64, userID string) ([]*types.FeishuUserAuthorization, error)
	FindActiveAuthorizationByOpenID(
		ctx context.Context, tenantID uint64, oauthAppID, openID string,
	) (*types.FeishuUserAuthorization, error)
	ListActiveAuthorizationsBySubject(ctx context.Context, tenantID uint64, oauthAppID, openID string) ([]*types.FeishuUserAuthorization, error)
	ListAuthorizationsDueForRefresh(ctx context.Context, activeAfter, refreshBefore time.Time, limit int) ([]*types.FeishuUserAuthorization, error)
	TouchAuthorization(ctx context.Context, tenantID uint64, id string, verifiedAt time.Time) error
	TryAcquireRefreshLease(ctx context.Context, tenantID uint64, id, leaseID string, until time.Time) (bool, error)
	ReleaseRefreshLease(ctx context.Context, tenantID uint64, id, leaseID string) error
	UpdateAuthorizationStatus(ctx context.Context, tenantID uint64, id, status string) error
	RevokeAuthorization(ctx context.Context, tenantID uint64, userID, id string, revokedAt time.Time) error
}
