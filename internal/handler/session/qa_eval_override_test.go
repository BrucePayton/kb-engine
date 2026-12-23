package session

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const ciEvalToken = "0123456789abcdef0123456789abcdef"

func ciEvalQARequest(t *testing.T, endpoint, env, token, fields string) *http.Request {
	t.Helper()
	ctx := types.WithPrincipal(t.Context(), types.Principal{Type: types.PrincipalWebUser, ID: "caller"})
	body := `{"query":"question",` + fields + `}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/"+endpoint+"/session-1", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if env != "" {
		req.Header.Set("X-Eval-Environment", env)
	}
	if token != "" {
		req.Header.Set("X-Eval-Internal-Token", token)
	}
	return req
}

func TestCIEvalQARequestOverrides(t *testing.T) {
	t.Setenv("EVAL_INTERNAL_TOKEN", ciEvalToken)
	const valid = `"eval_prompt_ref":{"name":" eval/spliced ","version":7},"eval_retrieval_override":{"rerank_enabled":false,"rerank_threshold":0}`
	const invalid = `"eval_prompt_ref":{"name":"../bad","version":0},"eval_retrieval_override":{"rerank_threshold":2}`
	for _, tc := range []struct {
		name, env, token, fields string
		authorized               bool
		threshold                float64
	}{
		{"ordinary", "", "", valid, false, 0},
		{"production", "production", ciEvalToken, valid, false, 0},
		{"staging", "staging", ciEvalToken, valid, false, 0},
		{"missing token", "ci-eval", "", valid, false, 0},
		{"wrong token", "ci-eval", strings.Repeat("x", 32), valid, false, 0},
		{"ignore invalid values outside eval", "staging", ciEvalToken, invalid, false, 0},
		{"ignore invalid values without token", "ci-eval", "", invalid, false, 0},
		{"authorized lower bound", "ci-eval", ciEvalToken, valid, true, 0},
		{"authorized upper bound", "ci-eval", ciEvalToken, strings.Replace(valid, `"rerank_threshold":0`, `"rerank_threshold":1`, 1), true, 1},
	} {
		for _, route := range []struct {
			endpoint, prefix string
			mode             qaMode
		}{
			{"agent-chat", "AgentQA", qaModeAgent},
			{"knowledge-chat", "KnowledgeQA", qaModeNormal},
		} {
			t.Run(route.endpoint+"/"+tc.name, func(t *testing.T) {
				h := &Handler{sessionService: engineTestSessions{}}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Params = gin.Params{{Key: "session_id", Value: "session-1"}}
				c.Request = ciEvalQARequest(t, route.endpoint, tc.env, tc.token, tc.fields)
				rc, _, err := h.parseQARequest(c, route.prefix)
				require.NoError(t, err)
				req := rc.buildQARequest()
				require.Equal(t, "question", req.Query)
				if !tc.authorized {
					require.Nil(t, rc.evalPromptRef)
					require.Nil(t, rc.evalRetrievalOverride)
					require.Nil(t, req.EvalPromptRef)
					require.Nil(t, req.EvalRetrievalOverride)
					return
				}
				require.Equal(t, &types.EvalPromptRef{Name: "eval/spliced", Version: 7}, req.EvalPromptRef)
				disabled := false
				require.Equal(t, &types.EvalRetrievalOverride{RerankEnabled: &disabled, RerankThreshold: &tc.threshold}, req.EvalRetrievalOverride)

				sessions := &reasoningSessionStub{}
				h.sessionService = sessions
				h.persistLastRequestState(rc.ctx, rc, route.mode)
				require.NotNil(t, sessions.state)
				for _, state := range []any{sessions.state, rc.assistantMessage.ExecutionContext} {
					raw, err := json.Marshal(state)
					require.NoError(t, err)
					require.NotContains(t, string(raw), "eval_prompt_ref")
					require.NotContains(t, string(raw), "eval_retrieval_override")
					require.NotContains(t, string(raw), "eval/spliced")
				}
			})
		}
	}
}

func TestCIEvalQAInvalidOverridesReturn400(t *testing.T) {
	t.Setenv("EVAL_INTERNAL_TOKEN", ciEvalToken)
	h := &Handler{sessionService: engineTestSessions{}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.POST("/api/v1/knowledge-chat/:session_id", h.KnowledgeQA)
	router.POST("/api/v1/agent-chat/:session_id", h.AgentQA)
	for _, endpoint := range []string{"knowledge-chat", "agent-chat"} {
		for _, tc := range []struct{ name, field, value string }{
			{"zero version", "eval_prompt_ref", `{"name":"eval/test","version":0}`},
			{"negative version", "eval_prompt_ref", `{"name":"eval/test","version":-1}`},
			{"traversal", "eval_prompt_ref", `{"name":"eval/../test","version":1}`},
			{"blank name", "eval_prompt_ref", `{"name":"  ","version":1}`},
			{"long name", "eval_prompt_ref", `{"name":"` + strings.Repeat("a", 256) + `","version":1}`},
			{"below zero", "eval_retrieval_override", `{"rerank_threshold":-0.001}`},
			{"above one", "eval_retrieval_override", `{"rerank_threshold":1.001}`},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				req := ciEvalQARequest(t, endpoint, "ci-eval", ciEvalToken, `"`+tc.field+`":`+tc.value)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), tc.field)
			})
		}
	}
}
