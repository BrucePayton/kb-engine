package router

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

func TestQueuedSyncLogIDsCollectsSyncAndBatchQueues(t *testing.T) {
	server := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	asynqClient := asynq.NewClientFromRedisClient(redisClient)
	t.Cleanup(func() {
		_ = asynqClient.Close()
		_ = redisClient.Close()
	})
	inspector := &asynqTaskInspector{inspector: asynq.NewInspectorFromRedisClient(redisClient), redis: redisClient}

	if _, err := asynqClient.Enqueue(
		asynq.NewTask(types.TypeDataSourceSync, []byte(`{"sync_log_id":"sync-live-1","data_source_id":"ds-1"}`)),
		asynq.Queue(types.QueueSync),
	); err != nil {
		t.Fatalf("enqueue sync task: %v", err)
	}
	if _, err := asynqClient.Enqueue(
		asynq.NewTask(types.TypeDataSourceDocumentProcess, []byte(`{"sync_log_id":"sync-batch-2","knowledge_id":"k-1"}`)),
		asynq.Queue(types.QueueIngestBatch),
	); err != nil {
		t.Fatalf("enqueue batch parse task: %v", err)
	}
	if _, err := asynqClient.Enqueue(
		asynq.NewTask(types.TypeSummaryGeneration, []byte(`{"sync_log_id":"sync-ignored-summary","knowledge_id":"k-2"}`)),
		asynq.Queue(types.QueueSummary),
	); err != nil {
		t.Fatalf("enqueue summary task: %v", err)
	}
	if _, err := asynqClient.Enqueue(
		asynq.NewTask(types.TypeDataSourceDocumentProcess, []byte(`{"sync_log_id":"sync-scheduled","knowledge_id":"k-3"}`)),
		asynq.Queue(types.QueueIngestBatch),
		asynq.ProcessIn(time.Hour),
	); err != nil {
		t.Fatalf("enqueue scheduled parse task: %v", err)
	}
	archived, err := asynqClient.Enqueue(
		asynq.NewTask(types.TypeDataSourceDocumentProcess, []byte(`{"sync_log_id":"sync-archived","knowledge_id":"k-4"}`)),
		asynq.Queue(types.QueueIngestBatch),
	)
	if err != nil {
		t.Fatalf("enqueue parse task to archive: %v", err)
	}
	if err := inspector.inspector.ArchiveTask(archived.Queue, archived.ID); err != nil {
		t.Fatalf("archive parse task: %v", err)
	}

	ids, supported, err := inspector.QueuedSyncLogIDs(context.Background())
	if err != nil {
		t.Fatalf("QueuedSyncLogIDs: %v", err)
	}
	if !supported {
		t.Fatal("expected supported=true for asynqTaskInspector")
	}
	if _, ok := ids["sync-live-1"]; !ok {
		t.Fatalf("missing sync-live-1 in %v", ids)
	}
	if _, ok := ids["sync-batch-2"]; !ok {
		t.Fatalf("missing sync-batch-2 in %v", ids)
	}
	if _, ok := ids["sync-scheduled"]; !ok {
		t.Fatalf("missing sync-scheduled in %v", ids)
	}
	if _, ok := ids["sync-ignored-summary"]; ok {
		t.Fatalf("summary task must not keep SyncLog alive: %v", ids)
	}
	if _, ok := ids["sync-archived"]; ok {
		t.Fatalf("archived task must not keep SyncLog alive: %v", ids)
	}
}

func TestQueuedSyncLogIDsNoopAndRedisErrors(t *testing.T) {
	ids, supported, err := (noopTaskInspector{}).QueuedSyncLogIDs(context.Background())
	if err != nil || supported || len(ids) != 0 {
		t.Fatalf("noopTaskInspector = (%v, %v, %v), want (empty, false, nil)", ids, supported, err)
	}

	server := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	inspector := &asynqTaskInspector{inspector: asynq.NewInspectorFromRedisClient(redisClient), redis: redisClient}
	server.Close()

	_, supported, err = inspector.QueuedSyncLogIDs(context.Background())
	if !supported || err == nil {
		t.Fatalf("expected (supported=true, err!=nil) when Redis is down, got supported=%v err=%v", supported, err)
	}
}
