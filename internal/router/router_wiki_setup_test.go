package router

import (
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWikiSetupAPIKeyPolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := &rbacGuards{}
	v1 := gin.New().Group("/api/v1")
	RegisterWikiPageRoutes(v1, &handler.WikiPageHandler{}, g)
	RegisterKnowledgeBaseRoutes(v1, &handler.KnowledgeBaseHandler{}, g)
	importPolicy := mustLookupAPIKeyPolicy(t, g, http.MethodPost, "/api/v1/knowledgebase/:kb_id/wiki/folders/import")
	require.True(t, policyHasCapability(importPolicy, types.APIKeyCapabilityIngest))
	require.False(t, policyHasCapability(importPolicy, types.APIKeyCapabilityRetrieve))
	enablePolicy := mustLookupAPIKeyPolicy(t, g, http.MethodPost, "/api/v1/knowledge-bases/:id/wiki/enable")
	require.True(t, policyHasCapability(enablePolicy, types.APIKeyCapabilityManageKnowledgeBases))
	require.False(t, policyHasCapability(enablePolicy, types.APIKeyCapabilityRetrieve))
	buildPolicy := mustLookupAPIKeyPolicy(t, g, http.MethodPost, "/api/v1/knowledge-bases/:id/wiki/build")
	require.True(t, policyHasCapability(buildPolicy, types.APIKeyCapabilityIngest))
	require.False(t, policyHasCapability(buildPolicy, types.APIKeyCapabilityRetrieve))
}
