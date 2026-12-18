package service

import (
	"context"
	"encoding/json"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type wikiBuildPendingRepo struct {
	interfaces.TaskPendingOpsRepository
	ops []*types.TaskPendingOp
}

func (r *wikiBuildPendingRepo) Enqueue(_ context.Context, op *types.TaskPendingOp) error {
	r.ops = append(r.ops, op)
	return nil
}

type wikiBuildEnqueuer struct {
	tasks []*asynq.Task
}

func (e *wikiBuildEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	e.tasks = append(e.tasks, task)
	return &asynq.TaskInfo{ID: "wiki-build-task"}, nil
}

func newWikiBuildService(kb *types.KnowledgeBase, documents []*types.Knowledge) (*knowledgeBaseService, *wikiBuildPendingRepo, *wikiBuildEnqueuer) {
	kbRepo := newFakeKBRepo()
	kbRepo.rows[kb.ID] = kb
	pendingRepo := &wikiBuildPendingRepo{}
	enqueuer := &wikiBuildEnqueuer{}
	return &knowledgeBaseService{
		repo:            kbRepo,
		kgRepo:          populatedKBKnowledgeRepo{items: documents},
		taskPendingRepo: pendingRepo,
		asynqClient:     enqueuer,
	}, pendingRepo, enqueuer
}

func TestBuildWikiQueuesCompletedEnabledDocumentsWithSingleTrigger(t *testing.T) {
	kb := &types.KnowledgeBase{
		ID:             "kb-wiki-build",
		TenantID:       7,
		SummaryModelID: "summary-model",
		IndexingStrategy: types.IndexingStrategy{
			VectorEnabled: true,
			WikiEnabled:   true,
		},
	}
	documents := []*types.Knowledge{
		{ID: "ready-1", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled"},
		{ID: "ready-2", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled"},
		{ID: "disabled", ParseStatus: types.ParseStatusCompleted, EnableStatus: "disabled"},
		{ID: "processing", ParseStatus: types.ParseStatusProcessing, EnableStatus: "enabled"},
		nil,
	}
	svc, pendingRepo, enqueuer := newWikiBuildService(kb, documents)

	result, err := svc.BuildWiki(ctxWithTenant(7), kb.ID)

	require.NoError(t, err)
	assert.Equal(t, "queued", result.Status)
	assert.NotEmpty(t, result.BuildID)
	assert.Equal(t, 2, result.DocumentCount)
	assert.Equal(t, 2, result.QueuedCount)
	assert.Equal(t, 3, result.SkippedCount)
	require.Len(t, pendingRepo.ops, 2)
	assert.Equal(t, []string{"ready-1", "ready-2"}, []string{pendingRepo.ops[0].DedupKey, pendingRepo.ops[1].DedupKey})
	for _, op := range pendingRepo.ops {
		assert.Equal(t, uint64(7), op.TenantID)
		assert.Equal(t, wikiTaskType, op.TaskType)
		assert.Equal(t, wikiTaskScope, op.Scope)
		assert.Equal(t, kb.ID, op.ScopeID)
	}
	require.Len(t, enqueuer.tasks, 1, "one trigger should drain all durable pending operations")
	assert.Equal(t, types.TypeWikiIngest, enqueuer.tasks[0].Type())
	var payload WikiIngestPayload
	require.NoError(t, json.Unmarshal(enqueuer.tasks[0].Payload(), &payload))
	assert.Equal(t, kb.ID, payload.KnowledgeBaseID)
	assert.Equal(t, uint64(7), payload.TenantID)
}

func TestBuildWikiRejectsDisabledWiki(t *testing.T) {
	svc, pendingRepo, enqueuer := newWikiBuildService(&types.KnowledgeBase{
		ID:             "kb-rag-only",
		TenantID:       7,
		SummaryModelID: "summary-model",
		IndexingStrategy: types.IndexingStrategy{
			VectorEnabled: true,
		},
	}, nil)

	_, err := svc.BuildWiki(ctxWithTenant(7), "kb-rag-only")

	require.Error(t, err)
	appErr, ok := apperrors.IsAppError(err)
	require.True(t, ok)
	assert.Equal(t, apperrors.ErrBadRequest, appErr.Code)
	assert.Empty(t, pendingRepo.ops)
	assert.Empty(t, enqueuer.tasks)
}

func TestBuildWikiRejectsMissingSynthesisModel(t *testing.T) {
	svc, _, _ := newWikiBuildService(&types.KnowledgeBase{
		ID:       "kb-no-model",
		TenantID: 7,
		IndexingStrategy: types.IndexingStrategy{
			WikiEnabled: true,
		},
	}, nil)

	_, err := svc.BuildWiki(ctxWithTenant(7), "kb-no-model")

	require.Error(t, err)
	appErr, ok := apperrors.IsAppError(err)
	require.True(t, ok)
	assert.Equal(t, apperrors.ErrBadRequest, appErr.Code)
}

func TestBuildWikiWithNoEligibleDocumentsDoesNotTriggerWorker(t *testing.T) {
	svc, pendingRepo, enqueuer := newWikiBuildService(&types.KnowledgeBase{
		ID:             "kb-empty-build",
		TenantID:       7,
		SummaryModelID: "summary-model",
		IndexingStrategy: types.IndexingStrategy{
			WikiEnabled: true,
		},
	}, []*types.Knowledge{{ID: "pending", ParseStatus: types.ParseStatusPending, EnableStatus: "disabled"}})

	result, err := svc.BuildWiki(ctxWithTenant(7), "kb-empty-build")

	require.NoError(t, err)
	assert.Equal(t, "no_eligible_documents", result.Status)
	assert.Zero(t, result.DocumentCount)
	assert.Zero(t, result.QueuedCount)
	assert.Equal(t, 1, result.SkippedCount)
	assert.Empty(t, pendingRepo.ops)
	assert.Empty(t, enqueuer.tasks)
}
