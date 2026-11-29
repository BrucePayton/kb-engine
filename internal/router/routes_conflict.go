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
	group.GET("/conflict-scans/:scan_id", g.Viewer(), g.KBAccessRead("id"), h.Report)
	group.GET("/conflict-groups", g.Viewer(), g.KBAccessRead("id"), h.Groups)
	group.GET("/conflicts", g.Viewer(), g.KBAccessRead("id"), h.List)
	group.GET("/conflicts/:case_id/preview", g.Viewer(), g.KBAccessRead("id"), h.Preview)
	group.GET("/conflicts/:case_id/decisions", g.Viewer(), g.KBAccessRead("id"), h.History)
	write := group.With(apiKeyIngest(apiKeyFullAccess()))
	write.POST("/conflict-scans", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Start)
	write.PUT("/conflict-scans/settings", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Configure)
	write.POST("/conflict-groups/:group_id/adoptions", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Adopt)
	write.POST("/conflicts/:case_id/decisions", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.Decide)
}
