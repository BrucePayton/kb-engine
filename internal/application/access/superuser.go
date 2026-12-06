package access

import (
	"context"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
)

// IsCrossTenantSuperuser reports whether a human caller may bypass workspace
// role gates through the user attribute and the cluster-wide flag.
func IsCrossTenantSuperuser(ctx context.Context, cfg *config.Config) bool {
	if cfg == nil || cfg.Tenant == nil || !cfg.Tenant.EnableCrossTenantAccess {
		return false
	}
	if _, hasAPIKeyScope := types.TenantAPIKeyScopeFromContext(ctx); hasAPIKeyScope {
		return false
	}
	u, ok := ctx.Value(types.UserContextKey).(*types.User)
	return ok && u != nil && u.CanAccessAllTenants
}
