package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type stubIMAgentService struct {
	interfaces.CustomAgentService
	agents map[string]*types.CustomAgent
}

func (s *stubIMAgentService) GetAgentByID(_ context.Context, id string) (*types.CustomAgent, error) {
	if ag, ok := s.agents[id]; ok {
		return ag, nil
	}
	return nil, fmt.Errorf("agent not found")
}

type noopIMAdapter struct{}

func (*noopIMAdapter) Platform() im.Platform                 { return "feishu" }
func (*noopIMAdapter) VerifyCallback(*gin.Context) error     { return nil }
func (*noopIMAdapter) ParseCallback(*gin.Context) (*im.IncomingMessage, error) {
	return nil, nil
}
func (*noopIMAdapter) SendReply(context.Context, *im.IncomingMessage, *im.ReplyMessage) error {
	return nil
}
func (*noopIMAdapter) HandleURLVerification(*gin.Context) bool { return false }

var imHandlerTestDBSeq atomic.Int64

func newIMHandlerTestEnv(t *testing.T, tenantID uint64, agentID string) (*IMHandler, *gin.Engine) {
	t.Helper()
	dsn := fmt.Sprintf("file:im-handler-test-%d?mode=memory&cache=shared", imHandlerTestDBSeq.Add(1))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, db.Exec(`CREATE TABLE im_channels (
		id TEXT PRIMARY KEY,
		tenant_id INTEGER NOT NULL,
		agent_id TEXT NOT NULL,
		platform TEXT NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		enabled NUMERIC NOT NULL DEFAULT 1,
		mode TEXT NOT NULL DEFAULT 'websocket',
		output_mode TEXT NOT NULL DEFAULT 'stream',
		locale TEXT NOT NULL DEFAULT '',
		knowledge_base_id TEXT DEFAULT '',
		bot_identity TEXT NOT NULL DEFAULT '',
		session_mode TEXT NOT NULL DEFAULT 'user',
		credentials TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME,
		updated_at DATETIME,
		deleted_at DATETIME
	)`).Error)

	agentSvc := &stubIMAgentService{
		agents: map[string]*types.CustomAgent{
			agentID: {ID: agentID, TenantID: tenantID, Name: "Test Agent"},
		},
	}
	svc := im.NewService(
		db, nil, nil, nil, agentSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)
	svc.RegisterAdapterFactory("feishu", func(
		context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error,
	) (im.Adapter, context.CancelFunc, error) {
		return &noopIMAdapter{}, func() {}, nil
	})

	h := NewIMHandler(svc)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/agents/:id/im-channels", h.CreateIMChannel)
	r.GET("/agents/:id/im-channels", h.ListIMChannels)
	r.PUT("/im-channels/:id", h.UpdateIMChannel)
	r.POST("/im-channels/:id/toggle", h.ToggleIMChannel)
	return h, r
}

func TestIMChannelMutationsRedactCredentials(t *testing.T) {
	const tenantID = uint64(7)
	const agentID = "agent-1"
	const initialSecret = "super-secret-feishu-token-123"
	const rotatedSecret = "rotated-secret-feishu-token-456"

	_, r := newIMHandlerTestEnv(t, tenantID, agentID)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		var reader *bytes.Reader
		if body != "" {
			reader = bytes.NewReader([]byte(body))
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), types.TenantIDContextKey, tenantID))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	assertRedactedChannelPayload := func(t *testing.T, rawBody []byte, wantConfigured bool, forbiddenSecrets ...string) map[string]any {
		t.Helper()
		raw := string(rawBody)
		for _, secret := range forbiddenSecrets {
			require.NotContains(t, raw, secret, "response must not leak raw credential value")
		}
		var envelope map[string]any
		require.NoError(t, json.Unmarshal(rawBody, &envelope))
		data, ok := envelope["data"].(map[string]any)
		require.True(t, ok, "expected object data payload, got %T", envelope["data"])
		_, hasCredentialsKey := data["credentials"]
		require.False(t, hasCredentialsKey, "response data must omit credentials field")
		configured, ok := data["credentials_configured"].(bool)
		require.True(t, ok, "response data must include boolean credentials_configured")
		require.Equal(t, wantConfigured, configured)
		return data
	}

	// 1. CreateIMChannel with credentials must redact plaintext secrets and set credentials_configured=true.
	createPayload := fmt.Sprintf(
		`{"platform":"feishu","name":"Feishu Bot","mode":"websocket","credentials":{"app_id":"cli_create_1","app_secret":%q}}`,
		initialSecret,
	)
	createResp := doReq(http.MethodPost, "/agents/"+agentID+"/im-channels", createPayload)
	require.Equal(t, http.StatusOK, createResp.Code, createResp.Body.String())
	createdData := assertRedactedChannelPayload(t, createResp.Body.Bytes(), true, initialSecret)
	channelID, ok := createdData["id"].(string)
	require.True(t, ok && channelID != "", "created channel must include id")

	// 2. UpdateIMChannel with rotated credentials must redact plaintext secrets and preserve credentials_configured=true.
	updatePayload := fmt.Sprintf(
		`{"name":"Feishu Bot Updated","credentials":{"app_id":"cli_update_2","app_secret":%q}}`,
		rotatedSecret,
	)
	updateResp := doReq(http.MethodPut, "/im-channels/"+channelID, updatePayload)
	require.Equal(t, http.StatusOK, updateResp.Code, updateResp.Body.String())
	updatedData := assertRedactedChannelPayload(t, updateResp.Body.Bytes(), true, initialSecret, rotatedSecret)
	require.Equal(t, "Feishu Bot Updated", updatedData["name"])

	// 3. ToggleIMChannel must also redact stored credentials.
	toggleResp := doReq(http.MethodPost, "/im-channels/"+channelID+"/toggle", "")
	require.Equal(t, http.StatusOK, toggleResp.Code, toggleResp.Body.String())
	toggledData := assertRedactedChannelPayload(t, toggleResp.Body.Bytes(), true, initialSecret, rotatedSecret)
	require.Equal(t, false, toggledData["enabled"])

	// 4. CreateIMChannel with empty credentials reports credentials_configured=false and still omits credentials.
	emptyResp := doReq(http.MethodPost, "/agents/"+agentID+"/im-channels", `{"platform":"feishu","name":"Empty Creds Bot","enabled":false}`)
	require.Equal(t, http.StatusOK, emptyResp.Code, emptyResp.Body.String())
	assertRedactedChannelPayload(t, emptyResp.Body.Bytes(), false)
}
