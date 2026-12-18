package handler

import (
	"net/http"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

type FeishuAuthorizationHandler struct {
	service interfaces.FeishuAuthorizationService
}

func NewFeishuAuthorizationHandler(service interfaces.FeishuAuthorizationService) *FeishuAuthorizationHandler {
	return &FeishuAuthorizationHandler{service: service}
}

func feishuAuthActor(c *gin.Context) (uint64, string, bool) {
	tenantID := c.GetUint64(types.TenantIDContextKey.String())
	userID := c.GetString(types.UserIDContextKey.String())
	if tenantID == 0 || userID == "" {
		c.Error(apperrors.NewUnauthorizedError("authenticated workspace user is required"))
		return 0, "", false
	}
	return tenantID, userID, true
}

type createFeishuOAuthAppRequest struct {
	Name      string `json:"name"`
	Brand     string `json:"brand"`
	AppID     string `json:"app_id" binding:"required"`
	AppSecret string `json:"app_secret" binding:"required"`
}

type feishuOAuthAppResponse struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Brand            string `json:"brand"`
	AppID            string `json:"app_id"`
	Enabled          bool   `json:"enabled"`
	SecretConfigured bool   `json:"secret_configured"`
}

func newFeishuOAuthAppResponse(app *types.FeishuOAuthApp) feishuOAuthAppResponse {
	return feishuOAuthAppResponse{
		ID: app.ID, Name: app.Name, Brand: app.Brand, AppID: app.AppID,
		Enabled: app.Enabled, SecretConfigured: app.AppSecret != "",
	}
}

func (h *FeishuAuthorizationHandler) CreateApp(c *gin.Context) {
	tenantID, _, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	var req createFeishuOAuthAppRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewBadRequestError("app_id and app_secret are required"))
		return
	}
	app := &types.FeishuOAuthApp{Name: req.Name, Brand: req.Brand, AppID: req.AppID, AppSecret: req.AppSecret}
	if err := h.service.SaveApp(c.Request.Context(), tenantID, app); err != nil {
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}
	c.JSON(http.StatusCreated, newFeishuOAuthAppResponse(app))
}

func (h *FeishuAuthorizationHandler) ListApps(c *gin.Context) {
	tenantID, _, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	apps, err := h.service.ListApps(c.Request.Context(), tenantID)
	if err != nil {
		c.Error(apperrors.NewInternalServerError(err.Error()))
		return
	}
	data := make([]feishuOAuthAppResponse, 0, len(apps))
	for _, app := range apps {
		data = append(data, newFeishuOAuthAppResponse(app))
	}
	c.JSON(http.StatusOK, gin.H{"data": data})
}

type startFeishuDeviceRequest struct {
	OAuthAppID string `json:"oauth_app_id" binding:"required"`
	Purpose    string `json:"purpose"`
}

func (h *FeishuAuthorizationHandler) StartDevice(c *gin.Context) {
	tenantID, userID, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	var req startFeishuDeviceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewBadRequestError("oauth_app_id is required"))
		return
	}
	result, err := h.service.StartDeviceAuthorization(c.Request.Context(), tenantID, userID, req.OAuthAppID, req.Purpose)
	if err != nil {
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (h *FeishuAuthorizationHandler) PollDevice(c *gin.Context) {
	tenantID, userID, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	result, err := h.service.PollDeviceAuthorization(c.Request.Context(), tenantID, userID, c.Param("attempt_id"))
	if err != nil {
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h *FeishuAuthorizationHandler) ListAuthorizations(c *gin.Context) {
	tenantID, userID, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	items, err := h.service.ListAuthorizations(c.Request.Context(), tenantID, userID)
	if err != nil {
		c.Error(apperrors.NewInternalServerError(err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": items})
}

func (h *FeishuAuthorizationHandler) Revoke(c *gin.Context) {
	tenantID, userID, ok := feishuAuthActor(c)
	if !ok {
		return
	}
	if err := h.service.RevokeAuthorization(c.Request.Context(), tenantID, userID, c.Param("id")); err != nil {
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}
	c.Status(http.StatusNoContent)
}
