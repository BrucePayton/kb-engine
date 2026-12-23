package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse/langfusetest"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestEvalRoutesRegistrationPrecedesGlobalMiddleware(t *testing.T) {
	mgr, capture := langfusetest.Start(t)
	endpoints := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/internal/eval/context-batch"},
		{http.MethodGet, "/api/v1/internal/eval/feedback-events"},
		{http.MethodPost, "/api/v1/internal/eval/kb-sample-units"},
		{http.MethodGet, "/api/v1/internal/eval/catalog"},
		{http.MethodPost, "/api/v1/internal/eval/prompts/invalidate"},
	}
	for _, ep := range endpoints {
		for _, token := range []string{"", "short", strings.Repeat("问", 12), strings.Repeat("a", 32)} {
			r := gin.New()
			registerEvalRoutes(r, handler.NewEvalContextHandler(&gorm.DB{}, token))
			r.Use(func(c *gin.Context) { t.Fatalf("%s reached global auth", ep.path) }, langfuse.GinMiddleware())
			for _, tc := range []struct {
				auth   string
				status int
				code   string
			}{
				{"", 401, "UNAUTHORIZED"},
				{"Basic " + token, 401, "UNAUTHORIZED"},
				{"Bearer " + strings.Repeat("b", 32), 401, "UNAUTHORIZED"},
				{"Bearer " + token, 400, "UNSUPPORTED_CONTRACT_VERSION"},
			} {
				req := httptest.NewRequest(ep.method, ep.path, nil)
				if tc.auth != "" {
					req.Header.Set("Authorization", tc.auth)
				}
				req.Header.Set("X-Eval-Contract-Version", "2.0")
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if token != strings.Repeat("a", 32) {
					require.Equal(t, http.StatusNotFound, w.Code, ep.path)
					require.Empty(t, r.Routes())
					continue
				}
				require.Equal(t, tc.status, w.Code, ep.path)
				require.Equal(t, "1.0", w.Header().Get("X-Eval-Contract-Version"), ep.path)
				var body struct{ Error struct{ Code string } }
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				require.Equal(t, tc.code, body.Error.Code, ep.path)
			}
		}
	}
	require.NoError(t, mgr.ForceFlush(t.Context()))
	require.Empty(t, capture.Spans())
}

type traceEmbedChannels struct{ interfaces.EmbedChannelService }

func (traceEmbedChannels) LookupForEmbed(context.Context, string, string) (*types.EmbedChannel, error) {
	return &types.EmbedChannel{ID: "channel", TenantID: 1, AllowedOrigins: []byte(`["https://example.test"]`)}, nil
}

type traceEmbedSessions struct{ interfaces.SessionService }

func (traceEmbedSessions) GetSessionByID(context.Context, uint64, string) (*types.Session, error) {
	return nil, nil
}

func TestEmbedAgentChatOpensRootTrace(t *testing.T) {
	mgr, capture := langfusetest.Start(t)
	r := gin.New()
	svc := traceEmbedChannels{}
	h := handler.NewEmbedChannelHandler(svc, traceEmbedSessions{}, nil, nil, nil, nil, nil, nil)
	tenant := &stubTenantService{get: func(context.Context, uint64) (*types.Tenant, error) { return &types.Tenant{ID: 1}, nil }}
	RegisterEmbedPublicRoutes(r, h, svc, tenant, nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/embed/channel/agent-chat/missing", nil)
	req.Header.Set("Authorization", "Embed fixture")
	req.Header.Set("Origin", "https://example.test")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.NoError(t, mgr.ForceFlush(t.Context()))
	spans := capture.Spans()
	require.Len(t, spans, 1)
	require.Equal(t, "POST /api/v1/embed/:channel_id/agent-chat/:session_id", spans[0].Name)
}
