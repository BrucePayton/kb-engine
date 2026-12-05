package service

import (
	"context"
	"encoding/json"
	"fmt"
	repo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"
)

func TestM4QueueWiki640(t *testing.T) {
	if os.Getenv("M4_FIXTURE_QUEUE") != "1" {
		t.Skip("run scripts/m4/run_queue.sh")
	}
	base := os.Getenv("M4_FAKE_FEISHU")
	u, e := url.Parse(base)
	require.NoError(t, e)
	require.Equal(t, "127.0.0.1", u.Hostname())
	t.Setenv("FEISHU_API_REQUESTS_PER_MINUTE", "600000")
	old := core.FeishuStreamCheckpointInterval
	core.FeishuStreamCheckpointInterval = 25
	defer func() { core.FeishuStreamCheckpointInterval = old }()
	pg := os.Getenv("M4_PG_PORT")
	db, e := gorm.Open(postgres.Open("host=127.0.0.1 port="+pg+" user=postgres dbname=m4_gate sslmode=disable"), &gorm.Config{Logger: gormlog.Default.LogMode(gormlog.Silent)})
	require.NoError(t, e)
	sqlDB, e := db.DB()
	require.NoError(t, e)
	defer sqlDB.Close()
	require.NoError(t, db.AutoMigrate(&types.DataSource{}, &types.SyncLog{}))
	ddl, e := os.ReadFile("../../../migrations/versioned/000139_sync_listing_pages.up.sql")
	require.NoError(t, e)
	require.NoError(t, db.Exec(string(ddl)).Error)
	ctx := context.Background()
	svc, ds, _, sink := newFeishuSyncServiceHarness(t, &feishuSelectedNodeServer{srv: &httptest.Server{URL: base}}, types.ConnectorTypeFeishu, []string{"space1"}, false)
	cfg := types.DataSourceConfig{Type: ds.Type, ResourceIDs: []string{"space1"}, Credentials: map[string]any{"base_url": base, "app_id": "m4-fixture", "app_secret": "m4-fixture-only"}, Settings: map[string]any{"parse_mode": "blocks"}}
	ds.Config, e = cfg.ToJSON()
	require.NoError(t, e)
	svc.listingPages = repo.NewListingCheckpointRepository(db)
	svc.dsRepo = repo.NewDataSourceRepository(db)
	svc.syncLogRepo = repo.NewSyncLogRepository(db)
	require.NoError(t, svc.dsRepo.Create(ctx, ds))
	opts := asynq.RedisClientOpt{Addr: "127.0.0.1:" + os.Getenv("M4_REDIS_PORT")}
	q := asynq.NewClient(opts)
	defer q.Close()
	svc.taskEnqueuer = q
	round := func(limit, expected int) {
		t.Helper()
		server := asynq.NewServer(opts, asynq.Config{Concurrency: 1, Queues: map[string]int{types.QueueSync: 1}, TaskCheckInterval: 50 * time.Millisecond, DelayedTaskCheckInterval: 200 * time.Millisecond, RetryDelayFunc: func(int, error, *asynq.Task) time.Duration { return 2 * time.Second }})
		mux := asynq.NewServeMux()
		done := make(chan error, 1)
		mux.HandleFunc(types.TypeDataSourceSync, func(c context.Context, task *asynq.Task) error { e := svc.ProcessSync(c, task); done <- e; return e })
		log, e := svc.ManualSyncWithOptions(ctx, ds.ID, types.ManualSyncOptions{MaxItems: limit})
		require.NoError(t, e)
		require.Equal(t, types.SyncLogStatusRunning, log.Status)
		require.NoError(t, server.Start(mux))
		defer server.Shutdown()
		if limit == 125 {
			select {
			case e = <-done:
				require.ErrorContains(t, e, "pagination")
			case <-time.After(45 * time.Second):
				t.Fatal("expected first worker failure")
			}
			persisted, err := svc.syncLogRepo.FindByID(ctx, log.ID)
			require.NoError(t, err)
			require.Equal(t, types.SyncLogStatusFailed, persisted.Status)
			var n int64
			require.NoError(t, db.Table("sync_listing_pages").Where("job_id=?", log.ID).Count(&n).Error)
			require.EqualValues(t, 2, n)
			t.Logf("first attempt failed at page 3; persisted pages=%d log=%s", n, log.ID)
		}
		select {
		case e = <-done:
			require.NoError(t, e)
		case <-time.After(45 * time.Second):
			t.Fatal("asynq delivery timed out")
		}
		persisted, e := svc.syncLogRepo.FindByID(ctx, log.ID)
		require.NoError(t, e)
		require.Equal(t, types.SyncLogStatusSuccess, persisted.Status)
		require.NotNil(t, persisted.FinishedAt)
		require.Equal(t, 0, persisted.ItemsFailed)
		var pages int64
		require.NoError(t, db.Table("sync_listing_pages").Where("job_id=?", log.ID).Count(&pages).Error)
		require.Zero(t, pages)
		if limit == 125 {
			r, e := http.Get(base + "/stats")
			require.NoError(t, e)
			defer r.Body.Close()
			var hits map[string]int
			require.NoError(t, json.NewDecoder(r.Body).Decode(&hits))
			require.Equal(t, 1, hits["page:0"])
			require.Equal(t, 1, hits["page:50"])
			require.Equal(t, 2, hits["page:100"])
		}
		require.Equal(t, expected, persisted.ItemsCreated)
		t.Logf("Redis job log=%s max_items=%d postgres_status=%s created=%d updated=%d", persisted.ID, limit, persisted.Status, persisted.ItemsCreated, persisted.ItemsUpdated)
	}
	round(125, 125)
	round(0, 515)
	round(0, 0)
	require.Len(t, sink.contents, 640)
	for i := range 640 {
		require.Contains(t, sink.contents[fmt.Sprintf("node%04d", i)], fmt.Sprintf("Synthetic content obj%04d", i))
	}
	latest, e := svc.dsRepo.FindByID(ctx, ds.ID)
	require.NoError(t, e)
	require.Len(t, decodeFeishuWikiCursor(t, latest).SpaceNodeTimes["space1"], 640)
}
