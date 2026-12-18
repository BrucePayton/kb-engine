package delegated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

const (
	refreshSkew        = 5 * time.Minute
	refreshRenewalSkew = 24 * time.Hour
	leaseTTL           = 45 * time.Second
	leasePoll          = 100 * time.Millisecond
)

type Resolver struct {
	repo       interfaces.FeishuAuthorizationRepository
	httpClient *http.Client
	now        func() time.Time
	accounts   func(string) string
}

func NewResolver(repo interfaces.FeishuAuthorizationRepository) core.DelegatedAuthorizationResolver {
	return &Resolver{
		repo: repo, httpClient: datasource.NewConnectorHTTPClient(30 * time.Second), now: time.Now,
		accounts: accountsBaseURL,
	}
}

func (r *Resolver) ResolveAccessTokenProvider(
	ctx context.Context, tenantID uint64, authorizationID string,
) (core.AccessTokenProvider, error) {
	if tenantID == 0 || strings.TrimSpace(authorizationID) == "" {
		return nil, errors.New("tenant_id and authorization_id are required for delegated Feishu access")
	}
	// Bind interactive operations to the WeKnora user who owns the grant. This
	// prevents another workspace member from reusing a guessed/leaked
	// authorization UUID. Background jobs deliberately have no human user (or a
	// synthetic system-* identity), so they can continue syncing the already
	// configured workspace data source.
	ownerUserID, _ := types.UserIDFromContext(ctx)
	if types.IsSyntheticUserID(ownerUserID) {
		ownerUserID = ""
	}
	return &tokenProvider{
		resolver: r, tenantID: tenantID, authorizationID: authorizationID,
		ownerUserID: ownerUserID,
	}, nil
}

type tokenProvider struct {
	resolver        *Resolver
	tenantID        uint64
	authorizationID string
	ownerUserID     string
}

func (p *tokenProvider) AccessToken(ctx context.Context) (string, error) {
	row, err := p.resolver.repo.GetAuthorization(ctx, p.tenantID, p.authorizationID)
	if err != nil {
		return "", fmt.Errorf("load Feishu delegated authorization: %w", err)
	}
	if row == nil {
		return "", errors.New("Feishu delegated authorization was not found")
	}
	if p.ownerUserID != "" && row.UserID != p.ownerUserID {
		return "", errors.New("Feishu delegated authorization was not found for the current user")
	}
	if row.Status != types.FeishuAuthorizationStatusActive {
		return "", fmt.Errorf("Feishu delegated authorization requires re-authorization (status=%s)", row.Status)
	}
	if missing := core.MissingDelegatedUserScopes(row.GrantedScopes); len(missing) > 0 {
		_ = p.resolver.repo.UpdateAuthorizationStatus(ctx, p.tenantID, row.ID, types.FeishuAuthorizationStatusReauthRequired)
		return "", fmt.Errorf("Feishu delegated authorization requires re-authorization: missing user scopes [%s]", strings.Join(missing, ", "))
	}
	now := p.resolver.now().UTC()
	refreshTokenNeedsRenewal := row.RefreshExpiresAt != nil && !row.RefreshExpiresAt.After(now.Add(refreshRenewalSkew))
	if row.AccessToken != "" && row.ExpiresAt.After(now.Add(refreshSkew)) && !refreshTokenNeedsRenewal {
		_ = p.resolver.repo.TouchAuthorization(ctx, p.tenantID, row.ID, now)
		return row.AccessToken, nil
	}
	if row.RefreshToken == "" || (row.RefreshExpiresAt != nil && !row.RefreshExpiresAt.After(now)) {
		_ = p.resolver.repo.UpdateAuthorizationStatus(ctx, p.tenantID, row.ID, types.FeishuAuthorizationStatusReauthRequired)
		return "", errors.New("Feishu delegated authorization requires re-authorization: refresh token is unavailable or expired")
	}
	return p.refresh(ctx, row)
}

func (p *tokenProvider) refresh(ctx context.Context, observed *types.FeishuUserAuthorization) (string, error) {
	for {
		leaseID := uuid.NewString()
		acquired, err := p.resolver.repo.TryAcquireRefreshLease(
			ctx, p.tenantID, p.authorizationID, leaseID, p.resolver.now().UTC().Add(leaseTTL),
		)
		if err != nil {
			return "", fmt.Errorf("claim Feishu token refresh lease: %w", err)
		}
		if acquired {
			return p.refreshAsOwner(ctx, observed, leaseID)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(leasePoll):
		}
		current, err := p.resolver.repo.GetAuthorization(ctx, p.tenantID, p.authorizationID)
		if err != nil {
			return "", err
		}
		if current == nil || current.Status != types.FeishuAuthorizationStatusActive {
			return "", errors.New("Feishu delegated authorization requires re-authorization")
		}
		if current.AccessToken != observed.AccessToken && current.ExpiresAt.After(p.resolver.now().UTC().Add(refreshSkew)) {
			return current.AccessToken, nil
		}
		observed = current
	}
}

func (p *tokenProvider) refreshAsOwner(
	ctx context.Context, observed *types.FeishuUserAuthorization, leaseID string,
) (string, error) {
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = p.resolver.repo.ReleaseRefreshLease(releaseCtx, p.tenantID, p.authorizationID, leaseID)
	}()
	row, err := p.resolver.repo.GetAuthorization(ctx, p.tenantID, p.authorizationID)
	if err != nil || row == nil {
		return "", errors.New("Feishu delegated authorization disappeared during refresh")
	}
	if row.AccessToken != observed.AccessToken && row.ExpiresAt.After(p.resolver.now().UTC().Add(refreshSkew)) {
		return row.AccessToken, nil
	}
	app, err := p.resolver.repo.GetApp(ctx, p.tenantID, row.OAuthAppID)
	if err != nil || app == nil {
		return "", errors.New("Feishu OAuth app is unavailable for token refresh")
	}
	payload, _ := json.Marshal(map[string]string{
		"grant_type": "refresh_token", "client_id": app.AppID,
		"client_secret": app.AppSecret, "refresh_token": row.RefreshToken,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.resolver.accounts(app.Brand)+"/oauth/v3/token", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := p.resolver.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("refresh Feishu user token: %w", err)
	}
	defer resp.Body.Close()
	var result struct {
		AccessToken           string `json:"access_token"`
		RefreshToken          string `json:"refresh_token"`
		ExpiresIn             int    `json:"expires_in"`
		RefreshTokenExpiresIn int    `json:"refresh_token_expires_in"`
		Scope                 string `json:"scope"`
		Error                 string `json:"error"`
		ErrorDescription      string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil {
		return "", fmt.Errorf("decode Feishu token refresh: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || result.Error != "" || result.AccessToken == "" {
		if result.Error == "invalid_grant" || result.Error == "invalid_token" || resp.StatusCode == http.StatusUnauthorized {
			_ = p.resolver.repo.UpdateAuthorizationStatus(ctx, p.tenantID, row.ID, types.FeishuAuthorizationStatusReauthRequired)
			return "", fmt.Errorf("Feishu delegated authorization requires re-authorization: %s", firstNonEmpty(result.ErrorDescription, result.Error))
		}
		return "", fmt.Errorf("refresh Feishu user token failed: status=%d error=%s", resp.StatusCode, firstNonEmpty(result.ErrorDescription, result.Error))
	}
	if result.ExpiresIn <= 0 {
		result.ExpiresIn = 7200
	}
	now := p.resolver.now().UTC()
	row.AccessToken = result.AccessToken
	if result.RefreshToken != "" {
		row.RefreshToken = result.RefreshToken
	}
	row.ExpiresAt = now.Add(time.Duration(result.ExpiresIn) * time.Second)
	if result.RefreshTokenExpiresIn > 0 {
		expires := now.Add(time.Duration(result.RefreshTokenExpiresIn) * time.Second)
		row.RefreshExpiresAt = &expires
	}
	if result.Scope != "" {
		if missing := core.MissingDelegatedUserScopes(result.Scope); len(missing) > 0 {
			_ = p.resolver.repo.UpdateAuthorizationStatus(ctx, p.tenantID, row.ID, types.FeishuAuthorizationStatusReauthRequired)
			return "", fmt.Errorf("Feishu refreshed an incomplete user token; missing scopes [%s]", strings.Join(missing, ", "))
		}
		row.GrantedScopes = result.Scope
	}
	row.Status = types.FeishuAuthorizationStatusActive
	row.LastVerifiedAt = &now
	if err := p.resolver.repo.SaveAuthorization(ctx, row); err != nil {
		return "", fmt.Errorf("persist refreshed Feishu user token: %w", err)
	}
	return result.AccessToken, nil
}

func accountsBaseURL(brand string) string {
	if brand == "lark" {
		return "https://accounts.larksuite.com"
	}
	return "https://accounts.feishu.cn"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return "unknown OAuth error"
}
