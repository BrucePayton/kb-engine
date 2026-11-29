package router

import (
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/gin-gonic/gin"
)

func RegisterConflictRoutes(r *gin.RouterGroup, h *handler.ConflictHandler, g *rbacGuards) {
	if h == nil {
		return
	}
	group := g.apiKeyGroup(r.Group("/knowledge-bases/:id"), apiKeyRetrieve(apiKeyFullAccess()))
	group.GET("/conflicts", g.Viewer(), g.KBAccessRead("id"), h.List)
	group.GET("/conflicts/:case_id/decisions", g.Viewer(), g.KBAccessRead("id"), h.History)
	write := group.With(apiKeyIngest(apiKeyFullAccess()))
	write.POST("/conflict-scans", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Start)
	write.PUT("/conflict-scans/settings", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Configure)
	write.POST("/conflicts/:case_id/decisions", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Decide)
}
