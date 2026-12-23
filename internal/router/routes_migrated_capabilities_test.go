package router

import (
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMigratedCapabilitiesAPIKeyPolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := &rbacGuards{}
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterKnowledgeRoutes(v1, &handler.KnowledgeHandler{}, g)
	RegisterKnowledgeBaseRoutes(v1, &handler.KnowledgeBaseHandler{}, g)
	RegisterFeishuAuthorizationRoutes(v1, &handler.FeishuAuthorizationHandler{}, g)

	require.NotPanics(t, func() {
		g.assertAPIKeyPoliciesMatchRoutes(r)
	})

	getPolicy := mustLookupAPIKeyPolicy(t, g, http.MethodGet, "/api/v1/knowledge/:id/retrieval-policy")
	require.True(t, policyHasCapability(getPolicy, types.APIKeyCapabilityRetrieve))

	putPolicy := mustLookupAPIKeyPolicy(t, g, http.MethodPut, "/api/v1/knowledge/:id/retrieval-policy")
	require.True(t, policyHasCapability(putPolicy, types.APIKeyCapabilityIngest))

	getACL := mustLookupAPIKeyPolicy(t, g, http.MethodGet, "/api/v1/knowledge-bases/:id/acl")
	require.True(t, policyHasCapability(getACL, types.APIKeyCapabilityRetrieve))

	putACL := mustLookupAPIKeyPolicy(t, g, http.MethodPut, "/api/v1/knowledge-bases/:id/acl")
	require.True(t, policyHasCapability(putACL, types.APIKeyCapabilityManageKnowledgeBases))

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/feishu-oauth/apps"},
		{http.MethodPost, "/api/v1/feishu-oauth/apps"},
		{http.MethodPost, "/api/v1/feishu-oauth/device"},
		{http.MethodPost, "/api/v1/feishu-oauth/device/start"},
		{http.MethodGet, "/api/v1/feishu-oauth/device/:attempt_id"},
		{http.MethodGet, "/api/v1/feishu-oauth/authorizations"},
		{http.MethodDelete, "/api/v1/feishu-oauth/authorizations/:id"},
	} {
		p := mustLookupAPIKeyPolicy(t, g, tc.method, tc.path)
		require.True(t, policyHasCapability(p, types.APIKeyCapabilityManageDataSources), "%s %s", tc.method, tc.path)
	}
}
