package conflict

import (
	"context"
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type countedChat struct {
	unusedChatMethods
	mu                   sync.Mutex
	calls, input, output int
}

func (m *countedChat) Chat(ctx context.Context, in []chat.Message, opt *chat.ChatOptions) (*types.ChatResponse, error) {
	r, err := m.unusedChatMethods.Chat(ctx, in, opt)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if r != nil {
		m.input += r.Usage.PromptTokens
		m.output += r.Usage.CompletionTokens
	}
	return r, err
}

type goldSource struct{ Title, Body string }
type goldSample struct {
	ID, Expected                string
	Anchors, Conditions, Matter []string
	A, B                        goldSource
}

func gold(t *testing.T) []goldSample {
	t.Helper()
	var file struct{ Cases []goldSample }
	raw, err := os.ReadFile("testdata/cross_document_gold.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &file))
	require.Len(t, file.Cases, 6)
	return file.Cases
}
func TestGoldAnnotations(t *testing.T) {
	for _, s := range gold(t) {
		for i, d := range []goldSource{s.A, s.B} {
			require.Contains(t, d.Body, s.Anchors[i])
			for _, term := range append(slices.Clone(s.Matter), s.Conditions...) {
				require.Contains(t, d.Body, term)
			}
		}
	}
}
func matchesAnchors(s goldSample, ids, quotes []string) bool {
	if len(ids) != 2 || len(quotes) != 2 {
		return false
	}
	for i, side := range []string{"a", "b"} {
		j := slices.Index(ids, s.ID+side)
		if j < 0 || !strings.Contains(quotes[j], s.Anchors[i]) {
			return false
		}
	}
	return true
}
func matchesProof(s goldSample, c Case) bool {
	if !matchesAnchors(s, []string{c.SourceA, c.SourceB}, []string{c.SideA.Quote, c.SideB.Quote}) {
		return false
	}
	for _, id := range []string{c.SourceA, c.SourceB} {
		var evidence []string
		for _, check := range c.Details.Proof.Checks {
			for _, ref := range check.Citations {
				if ref.SourceID == id {
					evidence = append(evidence, ref.Quote)
				}
			}
		}
		joined := strings.Join(evidence, "\n")
		for _, term := range append(slices.Clone(s.Conditions), s.Matter...) {
			if !strings.Contains(joined, term) {
				return false
			}
		}
	}
	return true
}

// Preserve successful production rule/proof checkpoints when a live evaluation
// is interrupted. Never restore scan state or decisions into the fresh fixture.
func evalCheckpoints(t *testing.T, db *gorm.DB, samples []goldSample) {
	t.Helper()
	root := os.Getenv("CONFLICT_EVAL_CHECKPOINT_DIR")
	if root == "" {
		return
	}
	require.NoError(t, os.MkdirAll(root, 0700))
	input, err := json.Marshal(samples)
	require.NoError(t, err)
	key := digest("qwen3.8-flash", os.Getenv("CONFLICT_EVAL_BASE_URL"), os.Getenv("CONFLICT_EVAL_PROVIDER"), string(input))
	store, err := gorm.Open(sqlite.Open(filepath.Join(root, key+".sqlite")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := store.DB()
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, store.Exec("CREATE TABLE IF NOT EXISTS conflict_cache(kb_id TEXT NOT NULL,cache_key TEXT NOT NULL,payload TEXT NOT NULL,PRIMARY KEY(kb_id,cache_key))").Error)
	copyRows := func(from, to *gorm.DB) {
		var rows []cacheRow
		require.NoError(t, from.Find(&rows).Error)
		if len(rows) > 0 {
			require.NoError(t, to.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 100).Error)
		}
	}
	copyRows(store, db)
	t.Cleanup(func() { copyRows(db, store) })
}

func evaluateGold(t *testing.T, samples []goldSample, m chat.Chat) {
	t.Helper()
	db, k := fixtureDatabase(t)
	for i, s := range samples {
		for j, d := range []goldSource{s.A, s.B} {
			id := s.ID + []string{"a", "b"}[j]
			require.NoError(t, db.Create(&types.Knowledge{ID: id, KnowledgeBaseID: k.ID, TenantID: k.TenantID, Title: d.Title, ParseStatus: "completed", EnableStatus: "enabled"}).Error)
			require.NoError(t, db.Create(&types.Chunk{ID: id, SeqID: int64(2*i + j + 1), KnowledgeID: id, KnowledgeBaseID: k.ID, TenantID: k.TenantID, ChunkType: "text", Content: d.Body, IsEnabled: true}).Error)
		}
	}
	counter := &countedChat{unusedChatMethods: m}
	q := &recordedQueue{}
	svc := New(db, modelService{model: counter}, q)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	start := time.Now()
	_, err := svc.Start(ctx, k)
	require.NoError(t, err)
	evalCheckpoints(t, db, samples)
	require.NoError(t, svc.Handle(ctx, q.task))
	v, err := svc.Overview(ctx, k, 1)
	require.NoError(t, err)
	run, err := svc.ScanReport(ctx, k, v.Scans[0].ID)
	require.NoError(t, err)
	st := run.Diagnostics
	t.Logf("status=%s rules=%d candidates=%d omitted=%d calls=%d input_tokens=%d output_tokens=%d elapsed=%s", v.Scans[0].Status, st.Rules, st.Candidates, st.Truncated, counter.calls, counter.input, counter.output, time.Since(start).Round(time.Second))
	require.Equal(t, "completed", v.Scans[0].Status)
	t.Logf("confirmed=%d excluded=%d insufficient=%d invalid_outputs=%d", st.Confirmed, st.Excluded, st.Insufficient, st.InvalidOutputs)
	var cases []Case
	require.NoError(t, db.Find(&cases).Error)
	matched := map[string]bool{}
	for _, s := range samples {
		recalled := slices.ContainsFunc(st.Comparisons, func(c Comparison) bool { return matchesAnchors(s, c.Sources, c.Quotes) })
		excluded := slices.ContainsFunc(st.Comparisons, func(c Comparison) bool { return matchesAnchors(s, c.Sources, c.Quotes) && c.Outcome == "excluded" })
		found := false
		for _, c := range cases {
			if matchesProof(s, c) {
				found = true
				if s.Expected == "confirmed" {
					matched[c.ID] = true
				}
			}
		}
		t.Logf("%s expected=%s clause_recalled=%t verified_evidence=%t explicit_exclusion=%t", s.ID, s.Expected, recalled, found, excluded)
		if s.Expected == "not_confirmed" && !excluded {
			t.Errorf("%s missing explicit exclusion for annotated clauses", s.ID)
		}
		if s.Expected == "confirmed" && !found {
			for _, pair := range st.Comparisons {
				if matchesAnchors(s, pair.Sources, pair.Quotes) {
					t.Logf("%s matched clause verdict=%s reason=%s", s.ID, pair.Outcome, pair.Reason)
				}
			}
			t.Errorf("%s missing annotated bilateral proof", s.ID)
		}
	}
	for _, c := range cases {
		if c.SourceA != c.SourceB && !matched[c.ID] {
			t.Errorf("unexpected or unsupported cross-document conflict %s/%s", c.SourceA, c.SourceB)
		}
	}
}
func liveChat(t *testing.T) chat.Chat {
	name := "qwen3.8-flash"
	if os.Getenv("CONFLICT_EVAL_MODEL") != "" {
		require.Equal(t, name, os.Getenv("CONFLICT_EVAL_MODEL"))
	}
	if os.Getenv("CONFLICT_EVAL_BASE_URL") == "" {
		t.Skip("set CONFLICT_EVAL_BASE_URL for qwen3.8-flash evaluation")
	}
	base := os.Getenv("CONFLICT_EVAL_BASE_URL")
	require.NotEmpty(t, base)
	m, err := chat.NewRemoteChat(&chat.ChatConfig{Source: types.ModelSourceRemote, Provider: os.Getenv("CONFLICT_EVAL_PROVIDER"), BaseURL: base, ModelName: name, APIKey: os.Getenv("CONFLICT_EVAL_API_KEY")})
	require.NoError(t, err)
	t.Logf("model=%s", name)
	return m
}
func TestConflictGold(t *testing.T) {
	m := liveChat(t)
	for _, sample := range gold(t) {
		t.Run(sample.ID, func(t *testing.T) { t.Parallel(); evaluateGold(t, []goldSample{sample}, m) })
	}
}
func TestConflictMixedGold(t *testing.T) { evaluateGold(t, gold(t), liveChat(t)) }
