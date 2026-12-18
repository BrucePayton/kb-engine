package service

import (
	"context"
	"sync"
	"time"

	feishuCore "github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	feishuRefreshSweepInterval = 6 * time.Hour
	feishuRefreshActiveWindow  = 30 * 24 * time.Hour
	feishuRefreshBeforeExpiry  = 24 * time.Hour
	feishuRefreshSweepLimit    = 500
)

// FeishuAuthorizationRefreshRunner keeps refresh tokens alive for recently
// active users. It ignores dormant grants and scans every six hours; the
// resolver makes a remote OAuth call only when renewal is actually due.
type FeishuAuthorizationRefreshRunner struct {
	repo     interfaces.FeishuAuthorizationRepository
	resolver feishuCore.DelegatedAuthorizationResolver
	now      func() time.Time
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

func NewFeishuAuthorizationRefreshRunner(
	repo interfaces.FeishuAuthorizationRepository,
	resolver feishuCore.DelegatedAuthorizationResolver,
) *FeishuAuthorizationRefreshRunner {
	return &FeishuAuthorizationRefreshRunner{
		repo: repo, resolver: resolver, now: time.Now,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
}

func (r *FeishuAuthorizationRefreshRunner) Start(ctx context.Context) {
	if r == nil || r.repo == nil || r.resolver == nil {
		return
	}
	go func() {
		defer close(r.done)
		r.sweep(context.WithoutCancel(ctx))
		ticker := time.NewTicker(feishuRefreshSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				r.sweep(context.WithoutCancel(ctx))
			case <-r.stop:
				return
			}
		}
	}()
}

func (r *FeishuAuthorizationRefreshRunner) Stop() {
	if r == nil {
		return
	}
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

func (r *FeishuAuthorizationRefreshRunner) sweep(ctx context.Context) {
	now := r.now().UTC()
	rows, err := r.repo.ListAuthorizationsDueForRefresh(
		ctx, now.Add(-feishuRefreshActiveWindow), now.Add(feishuRefreshBeforeExpiry), feishuRefreshSweepLimit,
	)
	if err != nil {
		logger.Warnf(ctx, "[FeishuAuth] proactive refresh scan failed: %v", err)
		return
	}
	for _, row := range rows {
		if row == nil {
			continue
		}
		itemCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		provider, resolveErr := r.resolver.ResolveAccessTokenProvider(itemCtx, row.TenantID, row.ID)
		if resolveErr == nil {
			_, resolveErr = provider.AccessToken(itemCtx)
		}
		cancel()
		if resolveErr != nil {
			logger.Warnf(ctx, "[FeishuAuth] proactive refresh failed for authorization %s: %v", row.ID, resolveErr)
			continue
		}
		logger.Infof(ctx, "[FeishuAuth] proactively refreshed authorization %s", row.ID)
	}
}
