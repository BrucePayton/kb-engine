package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	feishuCore "github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

type FeishuAuthorizationService struct {
	repo         interfaces.FeishuAuthorizationRepository
	httpClient   *http.Client
	now          func() time.Time
	accountsBase func(string) string
	openAPIBase  func(string) string
}

func NewFeishuAuthorizationService(repo interfaces.FeishuAuthorizationRepository) interfaces.FeishuAuthorizationService {
	return &FeishuAuthorizationService{
		repo: repo, httpClient: datasource.NewConnectorHTTPClient(30 * time.Second), now: time.Now,
		accountsBase: accountsBaseURL, openAPIBase: openAPIBaseURL,
	}
}

func (s *FeishuAuthorizationService) SaveApp(ctx context.Context, tenantID uint64, app *types.FeishuOAuthApp) error {
	if tenantID == 0 || app == nil || strings.TrimSpace(app.AppID) == "" || strings.TrimSpace(app.AppSecret) == "" {
		return errors.New("tenant_id, app_id and app_secret are required")
	}
	if utils.GetAESKey() == nil {
		return errors.New("SYSTEM_AES_KEY must be configured before saving a Feishu OAuth app")
	}
	app.TenantID = tenantID
	app.Brand = strings.ToLower(strings.TrimSpace(app.Brand))
	if app.Brand == "" {
		app.Brand = "feishu"
	}
	if app.Brand != "feishu" && app.Brand != "lark" {
		return fmt.Errorf("unsupported Feishu OAuth app brand %q", app.Brand)
	}
	if strings.TrimSpace(app.Name) == "" {
		app.Name = app.AppID
	}
	app.Enabled = true
	return s.repo.SaveApp(ctx, app)
}

func (s *FeishuAuthorizationService) ListApps(ctx context.Context, tenantID uint64) ([]*types.FeishuOAuthApp, error) {
	return s.repo.ListApps(ctx, tenantID)
}

type feishuDeviceAuthorizationResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	VerificationURL         string `json:"verification_url"`
	ChallengeURL            string `json:"challenge_url"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
	Error                   string `json:"error"`
	ErrorDescription        string `json:"error_description"`
}

func (s *FeishuAuthorizationService) StartDeviceAuthorization(
	ctx context.Context, tenantID uint64, userID, appID, purpose string,
) (*interfaces.FeishuDeviceAuthorizationResult, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, errors.New("authenticated user is required")
	}
	app, err := s.repo.GetApp(ctx, tenantID, appID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, errors.New("Feishu OAuth app not found or disabled")
	}
	requestedScopes, err := feishuCore.DelegatedOAuthScopesForPurpose(purpose)
	if err != nil {
		return nil, err
	}
	body := map[string]interface{}{
		"client_id": app.AppID, "client_secret": app.AppSecret, "scope": requestedScopes,
	}
	var remote feishuDeviceAuthorizationResponse
	status, err := s.postJSON(ctx, s.accountsBase(app.Brand)+"/oauth/v1/device_authorization", body, &remote)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 || remote.Error != "" || remote.DeviceCode == "" {
		return nil, fmt.Errorf("start Feishu device authorization: %s", oauthError(remote.Error, remote.ErrorDescription, status))
	}
	verificationURL := firstNonEmpty(remote.VerificationURIComplete, remote.VerificationURL, remote.ChallengeURL, remote.VerificationURI)
	if verificationURL == "" || remote.UserCode == "" {
		return nil, errors.New("Feishu device authorization response is missing verification URL or user code")
	}
	if remote.ExpiresIn <= 0 {
		remote.ExpiresIn = 600
	}
	if remote.Interval <= 0 {
		remote.Interval = 5
	}
	attempt := &types.FeishuOAuthAttempt{
		TenantID: tenantID, UserID: userID, OAuthAppID: app.ID, DeviceCode: remote.DeviceCode,
		UserCode: remote.UserCode, VerificationURL: verificationURL, RequestedScopes: requestedScopes,
		PollInterval: remote.Interval, Status: types.FeishuOAuthAttemptPending,
		ExpiresAt: s.now().UTC().Add(time.Duration(remote.ExpiresIn) * time.Second),
	}
	if err := s.repo.CreateAttempt(ctx, attempt); err != nil {
		return nil, err
	}
	return &interfaces.FeishuDeviceAuthorizationResult{
		AttemptID: attempt.ID, UserCode: attempt.UserCode, VerificationURL: attempt.VerificationURL,
		ExpiresAt: attempt.ExpiresAt, PollInterval: attempt.PollInterval,
	}, nil
}

type feishuOAuthTokenResponse struct {
	AccessToken           string `json:"access_token"`
	RefreshToken          string `json:"refresh_token"`
	TokenType             string `json:"token_type"`
	ExpiresIn             int    `json:"expires_in"`
	RefreshTokenExpiresIn int    `json:"refresh_token_expires_in"`
	Scope                 string `json:"scope"`
	Error                 string `json:"error"`
	ErrorDescription      string `json:"error_description"`
}

type feishuUserInfoResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Name   string `json:"name"`
		OpenID string `json:"open_id"`
	} `json:"data"`
}

func (s *FeishuAuthorizationService) PollDeviceAuthorization(
	ctx context.Context, tenantID uint64, userID, attemptID string,
) (*interfaces.FeishuDeviceAuthorizationStatus, error) {
	attempt, err := s.repo.GetAttempt(ctx, tenantID, userID, attemptID)
	if err != nil {
		return nil, err
	}
	if attempt == nil {
		return nil, errors.New("Feishu authorization attempt not found")
	}
	if attempt.Status != types.FeishuOAuthAttemptPending {
		return &interfaces.FeishuDeviceAuthorizationStatus{Status: attempt.Status}, nil
	}
	if !attempt.ExpiresAt.After(s.now().UTC()) {
		_ = s.repo.UpdateAttemptStatus(ctx, tenantID, userID, attempt.ID, types.FeishuOAuthAttemptExpired)
		return &interfaces.FeishuDeviceAuthorizationStatus{Status: types.FeishuOAuthAttemptExpired}, nil
	}
	app, err := s.repo.GetApp(ctx, tenantID, attempt.OAuthAppID)
	if err != nil || app == nil {
		return nil, errors.New("Feishu OAuth app not found or disabled")
	}
	body := map[string]interface{}{
		"grant_type": "urn:ietf:params:oauth:grant-type:device_code",
		"client_id":  app.AppID, "client_secret": app.AppSecret, "device_code": attempt.DeviceCode,
	}
	var token feishuOAuthTokenResponse
	statusCode, err := s.postJSON(ctx, s.accountsBase(app.Brand)+"/oauth/v3/token", body, &token)
	if err != nil {
		return nil, err
	}
	switch token.Error {
	case "authorization_pending", "slow_down":
		return &interfaces.FeishuDeviceAuthorizationStatus{Status: types.FeishuOAuthAttemptPending}, nil
	case "access_denied":
		_ = s.repo.UpdateAttemptStatus(ctx, tenantID, userID, attempt.ID, types.FeishuOAuthAttemptDenied)
		return &interfaces.FeishuDeviceAuthorizationStatus{Status: types.FeishuOAuthAttemptDenied}, nil
	case "expired_token":
		_ = s.repo.UpdateAttemptStatus(ctx, tenantID, userID, attempt.ID, types.FeishuOAuthAttemptExpired)
		return &interfaces.FeishuDeviceAuthorizationStatus{Status: types.FeishuOAuthAttemptExpired}, nil
	case "":
	default:
		return nil, fmt.Errorf("complete Feishu device authorization: %s", oauthError(token.Error, token.ErrorDescription, statusCode))
	}
	if statusCode < 200 || statusCode >= 300 || token.AccessToken == "" {
		return nil, fmt.Errorf("complete Feishu device authorization: %s", oauthError(token.Error, token.ErrorDescription, statusCode))
	}
	granted := strings.Fields(token.Scope)
	missing := missingScopes(strings.Fields(attempt.RequestedScopes), granted)
	if len(missing) > 0 {
		return nil, fmt.Errorf("Feishu issued an incomplete user token; missing scopes: [%s]; granted scopes: [%s]",
			strings.Join(missing, ", "), strings.Join(granted, ", "))
	}
	if strings.TrimSpace(token.RefreshToken) == "" {
		return nil, errors.New("Feishu did not issue a refresh token; revoke the previous grant and re-authorize with offline_access")
	}
	userInfo, err := s.getUserInfo(ctx, s.openAPIBase(app.Brand), token.AccessToken)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	if token.ExpiresIn <= 0 {
		token.ExpiresIn = 7200
	}
	authorization := &types.FeishuUserAuthorization{
		TenantID: tenantID, UserID: userID, OAuthAppID: app.ID, OpenID: userInfo.Data.OpenID,
		UserName: userInfo.Data.Name, AccessToken: token.AccessToken, RefreshToken: token.RefreshToken,
		GrantedScopes: strings.Join(granted, " "), ExpiresAt: now.Add(time.Duration(token.ExpiresIn) * time.Second),
		Status: types.FeishuAuthorizationStatusActive, LastVerifiedAt: &now,
	}
	if token.RefreshTokenExpiresIn > 0 {
		expires := now.Add(time.Duration(token.RefreshTokenExpiresIn) * time.Second)
		authorization.RefreshExpiresAt = &expires
	}
	if err := s.repo.SaveAuthorization(ctx, authorization); err != nil {
		return nil, err
	}
	_ = s.repo.UpdateAttemptStatus(ctx, tenantID, userID, attempt.ID, types.FeishuOAuthAttemptAuthorized)
	return &interfaces.FeishuDeviceAuthorizationStatus{
		Status: types.FeishuOAuthAttemptAuthorized, AuthorizationID: authorization.ID,
		UserName: authorization.UserName, OpenID: authorization.OpenID, GrantedScopes: granted,
		ExpiresAt: &authorization.ExpiresAt,
	}, nil
}

func (s *FeishuAuthorizationService) ListAuthorizations(ctx context.Context, tenantID uint64, userID string) ([]*types.FeishuUserAuthorization, error) {
	items, err := s.repo.ListAuthorizations(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	for _, item := range items {
		if item == nil || item.Status != types.FeishuAuthorizationStatusActive {
			continue
		}
		missingScopes := feishuCore.MissingDelegatedUserScopes(item.GrantedScopes)
		refreshUnavailable := item.RefreshToken == "" ||
			(item.RefreshExpiresAt != nil && !item.RefreshExpiresAt.After(now))
		if len(missingScopes) == 0 && !refreshUnavailable {
			continue
		}
		item.Status = types.FeishuAuthorizationStatusReauthRequired
		if err := s.repo.UpdateAuthorizationStatus(
			ctx, tenantID, item.ID, types.FeishuAuthorizationStatusReauthRequired,
		); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (s *FeishuAuthorizationService) RevokeAuthorization(ctx context.Context, tenantID uint64, userID, id string) error {
	return s.repo.RevokeAuthorization(ctx, tenantID, userID, id, s.now().UTC())
}

func (s *FeishuAuthorizationService) getUserInfo(ctx context.Context, baseURL, accessToken string) (*feishuUserInfoResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/open-apis/authen/v1/user_info", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get Feishu authorized user: %w", err)
	}
	defer resp.Body.Close()
	var result feishuUserInfoResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode Feishu authorized user: %w", err)
	}
	if resp.StatusCode != http.StatusOK || result.Code != 0 || result.Data.OpenID == "" {
		return nil, fmt.Errorf("get Feishu authorized user failed: status=%d code=%d msg=%s", resp.StatusCode, result.Code, result.Msg)
	}
	return &result, nil
}

func (s *FeishuAuthorizationService) postJSON(ctx context.Context, url string, body interface{}, out interface{}) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("decode OAuth response: %w", err)
	}
	return resp.StatusCode, nil
}

func accountsBaseURL(brand string) string {
	if brand == "lark" {
		return "https://accounts.larksuite.com"
	}
	return "https://accounts.feishu.cn"
}

func openAPIBaseURL(brand string) string {
	if brand == "lark" {
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func oauthError(code, description string, status int) string {
	if code == "" {
		code = fmt.Sprintf("HTTP %d", status)
	}
	if description == "" {
		return code
	}
	return code + ": " + description
}

func missingScopes(requested, granted []string) []string {
	have := make(map[string]struct{}, len(granted))
	for _, scope := range granted {
		have[scope] = struct{}{}
	}
	missing := make([]string, 0)
	for _, scope := range requested {
		if _, ok := have[scope]; !ok {
			missing = append(missing, scope)
		}
	}
	sort.Strings(missing)
	return missing
}
