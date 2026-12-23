package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type policyTestKnowledgeRepo struct {
	interfaces.KnowledgeRepository
	rows map[string]*types.Knowledge
}

func (r *policyTestKnowledgeRepo) GetKnowledgeByID(_ context.Context, tenantID uint64, id string) (*types.Knowledge, error) {
	row := r.rows[id]
	if row == nil || (tenantID != 0 && row.TenantID != tenantID) {
		return nil, nil
	}
	cp := *row
	return &cp, nil
}

func (r *policyTestKnowledgeRepo) UpdateKnowledge(_ context.Context, k *types.Knowledge) error {
	cp := *k
	r.rows[k.ID] = &cp
	return nil
}

func (r *policyTestKnowledgeRepo) ListKnowledgeByKnowledgeBaseID(_ context.Context, tenantID uint64, kbID string) ([]*types.Knowledge, error) {
	var out []*types.Knowledge
	for _, row := range r.rows {
		if row != nil && row.TenantID == tenantID && row.KnowledgeBaseID == kbID {
			cp := *row
			out = append(out, &cp)
		}
	}
	return out, nil
}

type policyTestKBService struct {
	interfaces.KnowledgeBaseService
	kb *types.KnowledgeBase
}

func (s *policyTestKBService) GetKnowledgeBaseByIDOnly(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *policyTestKBService) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func TestKnowledgeRetrievalPolicy_EffectiveWindowAndSupersede(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, CreatorID: "user-1"}
	oldDoc := &types.Knowledge{
		ID: "doc-old", TenantID: 7, KnowledgeBaseID: "kb-1",
		EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted,
	}
	enabledTrue := true
	require.NoError(t, oldDoc.SetRetrievalPolicy(&types.KnowledgeRetrievalPolicy{
		PolicyKey:      "tradein-battery-policy",
		VersionID:      "v1",
		Enabled:        &enabledTrue,
		PolicyRevision: 1,
	}))
	newDoc := &types.Knowledge{
		ID: "doc-new", TenantID: 7, KnowledgeBaseID: "kb-1",
		EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted,
	}

	repo := &policyTestKnowledgeRepo{rows: map[string]*types.Knowledge{
		"doc-old": oldDoc,
		"doc-new": newDoc,
	}}
	svc := &knowledgeService{
		repo:      repo,
		kbService: &policyTestKBService{kb: kb},
	}

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "user-1")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
	ctx = (&access.KBAccess{
		KnowledgeBase:     kb,
		Caller:            types.CallerFromContext(ctx),
		EffectiveTenantID: 7,
		Permission:        types.OrgRoleAdmin,
	}).Context(ctx)

	status, err := svc.ApplyRetrievalPolicy(ctx, "doc-new", &types.KnowledgeRetrievalPolicy{
		PolicyKey:              "tradein-battery-policy",
		VersionID:              "v2",
		Enabled:                &enabledTrue,
		EffectiveFrom:          "2020-01-01",
		EffectiveUntil:         "2099-01-01",
		SupersedeSamePolicyKey: true,
	})
	require.NoError(t, err)
	require.Equal(t, "active", status.WindowState)
	require.True(t, status.RetrievableNow)
	require.Equal(t, []string{"doc-old"}, status.SupersededDocumentIDs)
	require.Equal(t, "disabled", repo.rows["doc-old"].EnableStatus)
	require.False(t, repo.rows["doc-old"].IsRetrievableAt(time.Now()))

	// Scheduled future window blocks retrieval
	futureStatus, err := svc.ApplyRetrievalPolicy(ctx, "doc-new", &types.KnowledgeRetrievalPolicy{
		PolicyKey:     "tradein-battery-policy",
		EffectiveFrom: "2099-01-01",
	})
	require.NoError(t, err)
	require.Equal(t, "scheduled", futureStatus.WindowState)
	require.False(t, futureStatus.RetrievableNow)

	// Invalid date ordering rejected
	_, err = svc.ApplyRetrievalPolicy(ctx, "doc-new", &types.KnowledgeRetrievalPolicy{
		EffectiveFrom:  "2027-05-01",
		EffectiveUntil: "2027-05-01",
	})
	require.Error(t, err)
}

func TestKnowledgeBaseACL_PermissionsAndOwnerlessClaim(t *testing.T) {
	kbRepo := newFakeKBRepo()
	kbRepo.rows["kb-acl"] = &types.KnowledgeBase{
		ID: "kb-acl", TenantID: 7, Name: "Restricted KB", CreatorID: "owner-1",
	}
	svc := &knowledgeBaseService{
		repo:   kbRepo,
		kgRepo: populatedKBKnowledgeRepo{},
	}

	makeCtx := func(userID string, role types.TenantRole) context.Context {
		ctx := ctxWithTenant(7)
		ctx = context.WithValue(ctx, types.UserIDContextKey, userID)
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, role)
		return ctx
	}

	// Default ACL is unrestricted with CreatorID as OwnerID
	acl, err := svc.GetKnowledgeBaseACL(makeCtx("owner-1", types.TenantRoleContributor), "kb-acl")
	require.NoError(t, err)
	require.False(t, acl.Restricted)
	require.Equal(t, "owner-1", acl.OwnerID)

	// Unrelated contributor cannot update ACL
	_, err = svc.UpdateKnowledgeBaseACL(makeCtx("stranger", types.TenantRoleContributor), "kb-acl", &types.KnowledgeBaseMemberACL{
		Restricted: true,
	})
	require.Error(t, err)

	// Owner restricts KB to admin-2 + member-3
	updated, err := svc.UpdateKnowledgeBaseACL(makeCtx("owner-1", types.TenantRoleContributor), "kb-acl", &types.KnowledgeBaseMemberACL{
		Restricted: true,
		OwnerID:    "owner-1",
		AdminIDs:   []string{"admin-2"},
		MemberIDs:  []string{"member-3"},
	})
	require.NoError(t, err)
	require.True(t, updated.Restricted)

	// Filtered out for stranger, visible for member-3 and workspace admin
	filtered := filterKnowledgeBasesForCaller(makeCtx("stranger", types.TenantRoleContributor), []*types.KnowledgeBase{kbRepo.rows["kb-acl"]})
	require.Empty(t, filtered)
	visible := filterKnowledgeBasesForCaller(makeCtx("member-3", types.TenantRoleViewer), []*types.KnowledgeBase{kbRepo.rows["kb-acl"]})
	require.Len(t, visible, 1)

	// Mark ownerless by workspace admin, then contributor claims ownership
	_, err = svc.UpdateKnowledgeBaseACL(makeCtx("ws-admin", types.TenantRoleAdmin), "kb-acl", &types.KnowledgeBaseMemberACL{
		Restricted: true,
		Ownerless:  true,
		MemberIDs:  []string{"claimer-4"},
	})
	require.NoError(t, err)
	claimed, err := svc.UpdateKnowledgeBaseACL(makeCtx("claimer-4", types.TenantRoleContributor), "kb-acl", &types.KnowledgeBaseMemberACL{
		Restricted: true,
		Ownerless:  false,
		OwnerID:    "claimer-4",
	})
	require.NoError(t, err)
	require.Equal(t, "claimer-4", claimed.OwnerID)
	require.Equal(t, "claimer-4", kbRepo.rows["kb-acl"].CreatorID)

	// Scoped workspace API keys carry a synthetic UserID ("system-7") and Viewer role;
	// member ACL must not block allowed KBs while still enforcing KB allowlists.
	apiCaller := types.Caller{TenantID: 7, UserID: "system-7", Role: types.TenantRoleViewer}
	scopedKeyCtx := types.WithCaller(makeCtx("system-7", types.TenantRoleViewer), apiCaller)
	scopedKeyCtx = types.WithTenantAPIKeyScope(scopedKeyCtx, types.TenantAPIKeyScope{
		KeyID:            99,
		ScopeType:        types.APIKeyScopeTenant,
		KnowledgeBaseIDs: types.StringArray{"kb-acl"},
		Capabilities:     types.StringArray{string(types.APIKeyCapabilityRetrieve), string(types.APIKeyCapabilityIngest), string(types.APIKeyCapabilityManageKnowledgeBases)},
	})
	grant, err := access.ResolveKB(scopedKeyCtx, access.KBRequest{Caller: apiCaller}, kbRepo.rows["kb-acl"], types.OrgRoleEditor, nil, nil)
	require.NoError(t, err)
	require.Equal(t, types.OrgRoleAdmin, grant.Permission)
	require.Len(t, filterKnowledgeBasesForCaller(scopedKeyCtx, []*types.KnowledgeBase{kbRepo.rows["kb-acl"]}), 1)

	kbRepo.rows["kb-other"] = &types.KnowledgeBase{
		ID: "kb-other", TenantID: 7, Name: "Other Restricted KB",
		MemberACL: &types.KnowledgeBaseMemberACL{Restricted: true, OwnerID: "owner-1"},
	}
	_, err = access.ResolveKB(scopedKeyCtx, access.KBRequest{Caller: apiCaller}, kbRepo.rows["kb-other"], types.OrgRoleViewer, nil, nil)
	require.Error(t, err)
	_, err = svc.UpdateKnowledgeBaseACL(scopedKeyCtx, "kb-other", &types.KnowledgeBaseMemberACL{Restricted: false})
	require.Error(t, err)
}
