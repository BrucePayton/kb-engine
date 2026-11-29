package conflict

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type scanTask struct {
	ID     string `json:"task_id"`
	KB     string `json:"knowledge_base_id"`
	Tenant uint64 `json:"tenant_id"`
}

func (s *Service) enqueue(id, kb string, tenant uint64) error {
	payload, err := json.Marshal(scanTask{id, kb, tenant})
	if err != nil {
		return err
	}
	_, err = s.queue.Enqueue(asynq.NewTask(TaskType, payload), asynq.TaskID("conflict-"+id), asynq.Queue(types.QueueMaintenance), asynq.Timeout(time.Hour), asynq.MaxRetry(2))
	if errors.Is(err, asynq.ErrTaskIDConflict) || errors.Is(err, asynq.ErrDuplicateTask) {
		return nil
	}
	return err
}

// The generation is incremented by the source write transaction, including bulk imports and deletes.
// Redis and the in-process Lite executor can both recover work from this durable cursor.
func StartScheduler(s *Service, cleaner interfaces.ResourceCleaner) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if err := s.schedule(ctx); err != nil && ctx.Err() == nil {
				logger.Errorf(ctx, "schedule conflict scans: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	cleaner.RegisterWithName("ConflictScheduler", func() error { cancel(); <-done; return nil })
}

func (s *Service) schedule(ctx context.Context) error {
	var scopes []Scope
	err := s.db.WithContext(ctx).Select("conflict_scopes.kb_id, conflict_scopes.tenant_id, conflict_scopes.active").Joins("JOIN knowledge_bases k ON k.id = conflict_scopes.kb_id AND k.tenant_id = conflict_scopes.tenant_id AND k.deleted_at IS NULL").
		Where("active <> '' OR (enabled = ? AND scanned < generation AND NOT EXISTS (SELECT 1 FROM conflict_scans r WHERE r.kb_id=conflict_scopes.kb_id AND r.generation=conflict_scopes.generation AND r.status='failed'))", true).Find(&scopes).Error
	if err != nil {
		return err
	}
	var failed error
	for _, scope := range scopes {
		if scope.Active != "" {
			err = s.enqueue(scope.Active, scope.KBID, scope.TenantID)
		} else {
			_, err = s.Start(ctx, &types.KnowledgeBase{ID: scope.KBID, TenantID: scope.TenantID})
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

func (s *Service) Handle(ctx context.Context, t *asynq.Task) error {
	var job scanTask
	if err := json.Unmarshal(t.Payload(), &job); err != nil {
		return fmt.Errorf("invalid conflict task: %w", asynq.SkipRetry)
	}
	var run Scan
	if err := s.db.WithContext(ctx).Where("id=? AND kb_id=?", job.ID, job.KB).First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// KB deletion cascades to its queued scans.
			return nil
		}
		return err
	}
	if run.Status != "queued" && run.Status != "running" {
		return nil
	}
	var kb types.KnowledgeBase
	if err := s.db.WithContext(ctx).Where("id=? AND tenant_id=?", run.KBID, job.Tenant).First(&kb).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	ctx = context.WithValue(ctx, types.TenantIDContextKey, kb.TenantID)
	var found scanResult
	var err error
	if kb.ID == "" {
		err = ErrStale
	} else {
		found, err = s.detect(ctx, kb, run)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// Persist the partial run even when the queue deadline has already expired.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return s.finish(finishCtx, run, scanResult{}, context.DeadlineExceeded)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		logger.Warnf(ctx, "Conflict scan %s: %v", run.ID, err)
		// Queue retries reuse rule and judgment checkpoints. A superseded generation cannot be retried.
		if !errors.Is(err, ErrStale) && canRetry(ctx) {
			return err
		}
	}
	return s.finish(ctx, run, found, err)
}

func canRetry(ctx context.Context) bool {
	if n, maxRetry, ok := types.TaskRetryMetadataFromContext(ctx); ok {
		return n < maxRetry
	}
	n, ok := asynq.GetRetryCount(ctx)
	maxRetry, known := asynq.GetMaxRetry(ctx)
	return ok && known && n < maxRetry
}

func (s *Service) walkDocuments(ctx context.Context, k types.KnowledgeBase, begin func(int64) error, visit func(document) error) error {
	db := s.db.WithContext(ctx)
	chunksQuery := db.Model(&types.Chunk{}).Joins("JOIN knowledges k ON k.id=chunks.knowledge_id AND k.knowledge_base_id=chunks.knowledge_base_id AND k.tenant_id=chunks.tenant_id").
		Where("chunks.knowledge_base_id=? AND chunks.tenant_id=? AND chunks.is_enabled=? AND k.deleted_at IS NULL AND k.enable_status='enabled' AND (k.parse_status=? OR k.type=?)", k.ID, k.TenantID, true, types.ParseStatusCompleted, types.KnowledgeTypeFAQ).
		Where("chunks.chunk_type IN ?", []string{types.ChunkTypeText, types.ChunkTypeFAQ}).Session(&gorm.Session{})
	wikiQuery := db.Model(&types.WikiPage{}).Where("knowledge_base_id=? AND tenant_id=? AND status='published'", k.ID, k.TenantID).Session(&gorm.Session{})
	var n, w int64
	if err := chunksQuery.Count(&n).Error; err != nil {
		return err
	}
	if k.IsWikiEnabled() {
		if err := wikiQuery.Count(&w).Error; err != nil {
			return err
		}
	}
	if err := begin(n + w); err != nil {
		return err
	}
	var chunks []types.Chunk
	err := chunksQuery.Select("chunks.id,chunks.knowledge_id,chunks.content,chunks.chunk_type,chunks.metadata,chunks.start_at").FindInBatches(&chunks, 200, func(tx *gorm.DB, _ int) error {
		var ids []string
		for _, c := range chunks {
			ids = append(ids, c.KnowledgeID)
		}
		var parents []types.Knowledge
		if err := db.Select("id,title").Where("id IN ? AND knowledge_base_id=? AND tenant_id=?", ids, k.ID, k.TenantID).Find(&parents).Error; err != nil {
			return err
		}
		titles := map[string]string{}
		for _, p := range parents {
			titles[p.ID] = p.Title
		}
		for _, c := range chunks {
			body := c.Content
			title := titles[c.KnowledgeID]
			if c.ChunkType == types.ChunkTypeFAQ {
				meta, err := c.FAQMetadata()
				if err != nil {
					return err
				}
				if meta == nil {
					return fmt.Errorf("entry %s missing FAQ metadata", c.ID)
				}
				title = meta.StandardQuestion
				body = title + "\n" + strings.Join(meta.Answers, "\n")
			}
			if err := visit(document{Source: Source{ID: c.ID, Document: c.KnowledgeID, Kind: c.ChunkType, Title: title, Offset: c.StartAt, Version: digest(body, title)}, text: body}); err != nil {
				return err
			}
		}
		return nil
	}).Error
	if err != nil {
		return err
	}
	if k.IsWikiEnabled() {
		var pages []types.WikiPage
		err = wikiQuery.FindInBatches(&pages, 100, func(_ *gorm.DB, _ int) error {
			for _, p := range pages {
				if err := visit(document{Source: Source{ID: p.ID, Document: p.ID, Kind: "wiki", Title: p.Title, Slug: p.Slug, Chunks: p.ChunkRefs, Refs: p.SourceKnowledgeIDs(), Version: fmt.Sprint(p.Version)}, text: p.Content}); err != nil {
					return err
				}
			}
			return nil
		}).Error
	}
	return err
}

type cacheRow struct {
	KBID              string `gorm:"column:kb_id"`
	CacheKey, Payload string
}

func (cacheRow) TableName() string { return "conflict_cache" }
func cached[T any](db *gorm.DB, kb, key string, makeValue func() (T, error)) (T, error) {
	var v T
	var row cacheRow
	res := db.Where("kb_id=? AND cache_key=?", kb, key).Limit(1).Find(&row)
	if res.Error != nil {
		return v, res.Error
	}
	if res.RowsAffected != 0 {
		err := json.Unmarshal([]byte(row.Payload), &v)
		return v, err
	}
	v, err := makeValue()
	if err != nil {
		return v, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v, err
	}
	return v, db.Clauses(clause.OnConflict{DoNothing: true}).Create(&cacheRow{kb, key, string(b)}).Error
}

func evidenceKey(s Side) string {
	doc := s.Document
	if s.Kind == types.ChunkTypeFAQ {
		doc = s.ID
	}
	return digest(s.Kind, doc, s.Title, s.Passage, s.Quote)
}

// dropTranscripts folds a Wiki quotation into its unique referenced original rule.
func dropTranscripts(rules []Side) []Side {
	byQuote := map[string][]Side{}
	for _, r := range rules {
		if r.Kind != "wiki" {
			byQuote[r.Quote] = append(byQuote[r.Quote], r)
		}
	}
	kept := rules[:0]
	for _, r := range rules {
		matches := 0
		if r.Kind == "wiki" {
			for _, original := range byQuote[r.Quote] {
				if (slices.Contains(r.Chunks, original.ID) || slices.Contains(r.Refs, original.Document)) && original.Condition == r.Condition && original.Conclusion == r.Conclusion {
					matches++
				}
			}
		}
		if matches != 1 {
			kept = append(kept, r)
		}
	}
	return kept
}

type scanResult struct {
	cases    []Case
	baseline map[string]string
}

func recallKeys(r Side) []string {
	return []string{"subject/" + strings.ToLower(strings.TrimSpace(r.Subject)), "field/" + strings.ToLower(strings.TrimSpace(r.Field))}
}

func (s *Service) detect(ctx context.Context, k types.KnowledgeBase, run Scan) (scanResult, error) {
	db := s.db.WithContext(ctx)
	var scope Scope
	if err := db.Where("kb_id = ? AND tenant_id = ?", k.ID, k.TenantID).First(&scope).Error; err != nil {
		return scanResult{}, err
	}
	if scope.Active != run.ID || scope.Generation != run.Generation {
		return scanResult{}, ErrStale
	}
	update := db.Model(&Scan{}).Where("id=? AND status IN ?", run.ID, []string{"queued", "running"}).Session(&gorm.Session{})
	var model chat.Chat
	begin := func(total int64) error {
		if total > 0 {
			var err error
			model, err = s.models.GetChatModel(ctx, k.SummaryModelID)
			if err != nil {
				return err
			}
		}
		return update.Updates(map[string]any{"total": total, "processed": 0, "status": "running"}).Error
	}
	var rules []Side
	seen := map[string]bool{}
	counts := map[string]int{}
	processed := 0
	err := s.walkDocuments(ctx, k, begin, func(d document) error {
		key := digest("rules-v1", k.SummaryModelID, d.Kind, d.Document, d.text, d.Title)
		sides, err := cached(db, k.ID, key, func() ([]Side, error) { return extract(ctx, model, d) })
		if err != nil {
			return fmt.Errorf("source %s: %w", d.ID, err)
		}
		for _, side := range sides {
			side.Source = d.Source
			position := digest(side.ID, fmt.Sprint(side.Start), fmt.Sprint(side.End), side.Subject, side.Field, side.Condition, side.Conclusion)
			if !seen[position] {
				rules = append(rules, side)
				seen[position] = true
			}
		}
		processed++
		return update.Update("processed", processed).Error
	})
	if err != nil {
		return scanResult{}, err
	}
	rules = dropTranscripts(rules)
	for _, r := range rules {
		counts[evidenceKey(r)]++
	}
	previous := map[string]string{}
	if scope.Baseline != "" {
		if err := json.Unmarshal([]byte(scope.Baseline), &previous); err != nil {
			return scanResult{}, err
		}
	}
	keys := make([]string, len(rules))
	baseline := make(map[string]string, len(rules))
	stableSources := map[string]Side{}
	changed := make([]bool, len(rules))
	buckets := map[string][]int{}
	for i, r := range rules {
		key := evidenceKey(r)
		if counts[key] > 1 {
			key = digest(key, r.ID, fmt.Sprint(r.Start), r.Subject, r.Field, r.Condition, r.Conclusion)
		}
		keys[i] = key
		// Wiki provenance affects whether two rules are independent evidence.
		baseline[key] = digest("comparison-v1", k.SummaryModelID, r.Subject, r.Field,
			r.Condition, r.Conclusion, r.Title, strings.Join(r.Refs, "/"), strings.Join(r.Chunks, "/"))
		changed[i] = baseline[key] != previous[key]
		if !changed[i] {
			stableSources[key] = r
		}
		for _, bucket := range recallKeys(r) {
			buckets[bucket] = append(buckets[bucket], i)
		}
	}
	result := scanResult{baseline: baseline}
	if scope.LastRun != "" && len(stableSources) > 0 {
		var prior []Case
		err := db.Where("kb_id=? AND scan_id=?", k.ID, scope.LastRun).FindInBatches(&prior, 100, func(_ *gorm.DB, _ int) error {
			for _, c := range prior {
				a, okA := stableSources[c.KeyA]
				b, okB := stableSources[c.KeyB]
				if okA && okB {
					c.SideA = a
					c.SideB = b
					c.SourceA = a.ID
					c.SourceB = b.ID
					c.ScanID = run.ID
					result.cases = append(result.cases, c)
				}
			}
			return nil
		}).Error
		if err != nil {
			return scanResult{}, err
		}
	}
	for i, r := range rules {
		if !changed[i] {
			continue
		}
		candidates := map[int]bool{}
		for _, key := range recallKeys(r) {
			for _, n := range buckets[key] {
				if n != i && (!changed[n] || n < i) {
					candidates[n] = true
				}
			}
		}
		for n := range candidates {
			a, b := rules[n], r
			ak, bk := keys[n], keys[i]
			if a.Quote == b.Quote && (a.ID == b.ID || slices.Contains(b.Refs, a.Document) || slices.Contains(a.Refs, b.Document)) {
				continue
			}
			if ak > bk {
				ak, bk = bk, ak
				a, b = b, a
			}
			id := digest(k.ID, ak, bk)
			proof, err := cached(db, k.ID, digest("proof-v1", id, baseline[ak], baseline[bk]), func() (verdict, error) { return judge(ctx, model, a, b) })
			if err != nil {
				return scanResult{}, err
			}
			if proof.Confirmed {
				result.cases = append(result.cases, Case{ID: id, KBID: k.ID, KeyA: ak, KeyB: bk, SourceA: a.ID, SourceB: b.ID, SideA: a, SideB: b, Status: "pending", Revision: 1, ScanID: run.ID, Reason: proof.Reason})
			}
		}
	}
	return result, nil
}

func (s *Service) finish(ctx context.Context, run Scan, found scanResult, detectErr error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var scope Scope
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("kb_id=?", run.KBID).First(&scope).Error; err != nil {
			return err
		}
		if scope.Active != run.ID {
			return nil
		}
		changes := map[string]any{"active": ""}
		status, msg := "completed", ""
		switch {
		case scope.Generation != run.Generation || errors.Is(detectErr, ErrStale):
			status = "superseded"
		case detectErr != nil:
			status = "failed"
			msg = "Detection incomplete. See the server log for scan " + run.ID
		default:
			for _, c := range found.cases {
				// Persist findings only after coverage is complete. Preserve concurrent human decisions.
				var existing Case
				res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", c.ID).Limit(1).Find(&existing)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected > 0 {
					c.Revision = existing.Revision
					c.Status = existing.Status
					if c.Status == "stale" {
						c.Revision++
						c.Status = "pending"
						var last Decision
						if err := tx.Where("case_id=?", c.ID).Order("revision DESC").Limit(1).Find(&last).Error; err != nil {
							return err
						}
						if last.Action != "" && last.Action != "undo" {
							c.Status = last.Action
						}
					}
				}
				if err := tx.Save(&c).Error; err != nil {
					return err
				}
			}
			if err := tx.Model(&Case{}).Where("kb_id=? AND scan_id<>? AND status<>'stale'", run.KBID, run.ID).Updates(map[string]any{"status": "stale", "revision": gorm.Expr("revision+1")}).Error; err != nil {
				return err
			}
			encoded, err := json.Marshal(found.baseline)
			if err != nil {
				return err
			}
			changes["baseline"] = string(encoded)
			changes["last_run"] = run.ID
			changes["scanned"] = run.Generation
		}
		if err := tx.Model(&Scope{}).Where("kb_id=?", run.KBID).Updates(changes).Error; err != nil {
			return err
		}
		return tx.Model(&Scan{}).Where("id=?", run.ID).Updates(map[string]any{"status": status, "error": msg}).Error
	})
}
