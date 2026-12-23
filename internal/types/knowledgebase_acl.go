package types

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"slices"
	"strings"
)

// KnowledgeBaseMemberACL enforces per-KB member visibility & admin roles within a workspace.
// When Restricted is false (the default for legacy/unrestricted KBs), all members of the
// owning workspace inherit standard tenant-role permissions.
type KnowledgeBaseMemberACL struct {
	Restricted bool     `yaml:"restricted" json:"restricted"`
	OwnerID    string   `yaml:"owner_id,omitempty" json:"owner_id,omitempty"`
	AdminIDs   []string `yaml:"admin_ids,omitempty" json:"admin_ids,omitempty"`
	MemberIDs  []string `yaml:"member_ids,omitempty" json:"member_ids,omitempty"`
	Ownerless  bool     `yaml:"ownerless,omitempty" json:"ownerless,omitempty"`
	UpdatedAt  string   `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
}

func (a KnowledgeBaseMemberACL) Value() (driver.Value, error) {
	return json.Marshal(a)
}

func (a *KnowledgeBaseMemberACL) Scan(value interface{}) error {
	if value == nil {
		return nil
	}
	var b []byte
	switch v := value.(type) {
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return nil
	}
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, a)
}

func dedupTrimmedIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// Normalize cleans whitespace and deduplicates member/admin ID slices.
func (a *KnowledgeBaseMemberACL) Normalize() {
	if a == nil {
		return
	}
	a.OwnerID = strings.TrimSpace(a.OwnerID)
	a.AdminIDs = dedupTrimmedIDs(a.AdminIDs)
	a.MemberIDs = dedupTrimmedIDs(a.MemberIDs)
	if a.Ownerless {
		a.OwnerID = ""
	}
}

// EffectiveOwnerID returns the active owner ID of the KB, respecting Ownerless and MemberACL.OwnerID.
func (kb *KnowledgeBase) EffectiveOwnerID() string {
	if kb == nil {
		return ""
	}
	if kb.MemberACL != nil {
		if kb.MemberACL.Ownerless {
			return ""
		}
		if owner := strings.TrimSpace(kb.MemberACL.OwnerID); owner != "" {
			return owner
		}
	}
	return strings.TrimSpace(kb.CreatorID)
}

// EffectiveCreatorForCaller returns the effective owner/manager ID for RBAC ownership checks.
// When callerUserID is a listed KB Admin (and not ownerless-blocked), returning callerUserID
// allows Contributor-level KB Admins or transferred KB Owners to pass OwnedKBOrAdmin().
func (kb *KnowledgeBase) EffectiveCreatorForCaller(callerUserID string) string {
	if kb == nil {
		return ""
	}
	uid := strings.TrimSpace(callerUserID)
	ownerID := kb.EffectiveOwnerID()
	if uid != "" {
		if ownerID != "" && uid == ownerID {
			return uid
		}
		if kb.MemberACL != nil && slices.Contains(kb.MemberACL.AdminIDs, uid) {
			return uid
		}
	}
	return ownerID
}

// ResolveSameTenantMemberPermission evaluates member-level ACL for a caller in the same workspace.
// Returns (grantedRole, true) when allowed, or ("", false) when member-level ACL denies access.
func (kb *KnowledgeBase) ResolveSameTenantMemberPermission(ctx context.Context, caller Caller) (OrgMemberRole, bool) {
	if kb == nil || caller.TenantID == 0 || kb.TenantID != caller.TenantID {
		return "", false
	}
	if kb.MemberACL == nil || !kb.MemberACL.Restricted {
		return OrgRoleAdmin, true
	}
	// Machine principals (scoped API keys / MCP endpoints) carry a synthetic UserID
	// and are governed by API-key KB allowlists and capabilities rather than member ACL.
	if ctx != nil {
		if _, ok := TenantAPIKeyScopeFromContext(ctx); ok {
			return OrgRoleAdmin, true
		}
	}
	uid := strings.TrimSpace(caller.UserID)
	if uid == "" {
		return OrgRoleAdmin, true
	}
	// Workspace owners and admins always retain governance access across their workspace.
	if caller.Role.HasPermission(TenantRoleAdmin) {
		return OrgRoleAdmin, true
	}
	ownerID := kb.EffectiveOwnerID()
	if ownerID != "" && uid == ownerID {
		if caller.Role.HasPermission(TenantRoleContributor) {
			return OrgRoleAdmin, true
		}
		return OrgRoleViewer, true
	}
	if slices.Contains(kb.MemberACL.AdminIDs, uid) {
		if caller.Role.HasPermission(TenantRoleContributor) {
			return OrgRoleEditor, true
		}
		return OrgRoleViewer, true
	}
	if slices.Contains(kb.MemberACL.MemberIDs, uid) {
		return OrgRoleViewer, true
	}
	return "", false
}
