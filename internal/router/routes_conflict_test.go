package router

import (
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestConflictRoutesRejectForeignKB(t *testing.T) {
	lookup := &stubWikiKBLookup{kbs: map[string]*types.KnowledgeBase{"foreign": {ID: "foreign", TenantID: 88}}}
	r := newKBRouteTestEngine(t, 1, lookup, &types.TenantAPIKeyScope{FullAccess: true}, func(r *gin.RouterGroup, g *rbacGuards) { RegisterConflictRoutes(r, &handler.ConflictHandler{}, g) })
	for _, tc := range []struct{ method, path string }{{"GET", "conflicts/c/preview"}, {"GET", "conflict-scans/r"}, {"GET", "conflict-groups"}, {"POST", "conflict-groups/g/adoptions"}, {"GET", "conflicts"}, {"GET", "conflicts/c/decisions"}, {"POST", "conflict-scans"}, {"PUT", "conflict-scans/settings"}, {"POST", "conflicts/c/decisions"}} {
		req := httptest.NewRequest(tc.method, "/api/v1/knowledge-bases/foreign/"+tc.path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, 403, rec.Code)
	}
}
