package service

import (
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
)

func documentProcessTaskOptions(cfg *config.Config, extra ...asynq.Option) []asynq.Option {
	opts := []asynq.Option{
		asynq.Queue(types.QueueDefault),
		asynq.Timeout(config.DocumentProcessTimeout(cfg)),
		asynq.MaxRetry(3),
	}
	opts = append(opts, extra...)
	return opts
}

func documentProcessBatchTaskOptions(cfg *config.Config, extra ...asynq.Option) []asynq.Option {
	opts := []asynq.Option{
		asynq.Timeout(config.DocumentProcessTimeout(cfg)),
		asynq.MaxRetry(4),
	}
	opts = append(opts, extra...)
	opts = append(opts, asynq.Queue(types.QueueIngestBatch))
	return opts
}

func documentProcessTaskRoute(cfg *config.Config, payload types.DocumentProcessPayload, extra ...asynq.Option) (string, []asynq.Option) {
	if payload.SyncLogID != "" || payload.DataSourceID != "" {
		return types.TypeDataSourceDocumentProcess, documentProcessBatchTaskOptions(cfg, extra...)
	}
	return types.TypeDocumentProcess, documentProcessTaskOptions(cfg, extra...)
}

func knowledgePostProcessTaskOptions() []asynq.Option {
	return []asynq.Option{
		asynq.Queue(types.QueuePostProcess),
		asynq.MaxRetry(3),
		asynq.Timeout(30 * time.Minute),
	}
}
