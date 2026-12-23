package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type summaryCascadeChunkRepo struct {
	interfaces.ChunkRepository
	chunks map[string]*types.Chunk
}

func (r *summaryCascadeChunkRepo) GetChunkByID(_ context.Context, _ uint64, id string) (*types.Chunk, error) {
	row := r.chunks[id]
	if row == nil {
		return nil, ErrChunkNotFound
	}
	cp := *row
	return &cp, nil
}

func (r *summaryCascadeChunkRepo) SaveChunkRevision(
	_ context.Context, chunk *types.Chunk, _ *types.ChunkRevision, _ int,
) error {
	cp := *chunk
	r.chunks[chunk.ID] = &cp
	return nil
}

func (r *summaryCascadeChunkRepo) ListChunkByParentID(_ context.Context, _ uint64, parentID string) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, row := range r.chunks {
		if row != nil && row.ParentChunkID == parentID {
			cp := *row
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *summaryCascadeChunkRepo) UpdateChunkFieldsByIDs(
	_ context.Context, _ uint64, ids []string, fields map[string]interface{},
) error {
	for _, id := range ids {
		row := r.chunks[id]
		if row == nil {
			continue
		}
		if enabled, ok := fields["is_enabled"].(bool); ok {
			row.IsEnabled = enabled
		}
		if status, ok := fields["index_status"].(string); ok {
			row.IndexStatus = status
		}
	}
	return nil
}

func makeChunkEditTestCtx() context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	return (&access.KBAccess{
		KnowledgeBase:     &types.KnowledgeBase{ID: "kb", TenantID: 1},
		Caller:            types.CallerFromContext(ctx),
		EffectiveTenantID: 1,
		Permission:        types.OrgRoleEditor,
	}).Context(ctx)
}

func TestUpdateDocumentChunk_CascadesIsEnabledToChildSummaryChunks(t *testing.T) {
	repo := &summaryCascadeChunkRepo{chunks: map[string]*types.Chunk{
		"text-1": {
			ID: "text-1", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
			Content: "obsolete policy body", SourceContent: "obsolete policy body",
			ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
		},
		"summary-1": {
			ID: "summary-1", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
			ParentChunkID: "text-1", Content: "auto summary of obsolete policy",
			ChunkType: types.ChunkTypeSummary, IsEnabled: true, IndexStatus: "ready",
		},
		"other-summary": {
			ID: "other-summary", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
			ParentChunkID: "text-2", Content: "other summary",
			ChunkType: types.ChunkTypeSummary, IsEnabled: true, IndexStatus: "ready",
		},
	}}
	svc := &chunkService{
		chunkRepository: repo,
		knowledgeRepo:   editableChunkKnowledgeRepo{},
		kbRepository:    editableChunkKBRepo{},
	}
	ctx := makeChunkEditTestCtx()

	disable := false
	updated, err := svc.UpdateDocumentChunk(ctx, "text-1", nil, &disable, nil)
	require.NoError(t, err)
	require.False(t, updated.IsEnabled)
	require.False(t, repo.chunks["summary-1"].IsEnabled, "child summary chunk must be disabled when parent text chunk is disabled")
	require.Equal(t, "ready", repo.chunks["summary-1"].IndexStatus)
	require.True(t, repo.chunks["other-summary"].IsEnabled, "unrelated summary chunk must remain untouched")

	enable := true
	updated, err = svc.UpdateDocumentChunk(ctx, "text-1", nil, &enable, nil)
	require.NoError(t, err)
	require.True(t, updated.IsEnabled)
	require.True(t, repo.chunks["summary-1"].IsEnabled, "child summary chunk must re-enable with parent text chunk")
}

func TestUpdateDocumentChunk_AllowsSummaryIsEnabledToggleButRejectsContentEdit(t *testing.T) {
	repo := &summaryCascadeChunkRepo{chunks: map[string]*types.Chunk{
		"text-1": {
			ID: "text-1", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
			Content: "text body", ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
		},
		"summary-1": {
			ID: "summary-1", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
			ParentChunkID: "text-1", Content: "auto summary",
			ChunkType: types.ChunkTypeSummary, IsEnabled: true, IndexStatus: "ready",
		},
	}}
	svc := &chunkService{
		chunkRepository: repo,
		knowledgeRepo:   editableChunkKnowledgeRepo{},
		kbRepository:    editableChunkKBRepo{},
	}
	ctx := makeChunkEditTestCtx()

	// Content edit on summary chunk is still rejected
	editedBody := "manual summary edit"
	_, err := svc.UpdateDocumentChunk(ctx, "summary-1", &editedBody, nil, nil)
	require.ErrorContains(t, err, "only text")

	// Toggling is_enabled directly on summary chunk succeeds
	disable := false
	updated, err := svc.UpdateDocumentChunk(ctx, "summary-1", nil, &disable, nil)
	require.NoError(t, err)
	require.False(t, updated.IsEnabled)
	require.False(t, repo.chunks["summary-1"].IsEnabled)
}
