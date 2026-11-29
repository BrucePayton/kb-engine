package conflict

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type recordedQueue struct{ task *asynq.Task }

func (q *recordedQueue) Enqueue(t *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	q.task = t
	return &asynq.TaskInfo{}, nil
}

type fixtureChat struct {
	unusedChatMethods
	calls int
	fail  bool
}

func (m *fixtureChat) Chat(ctx context.Context, messages []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	if m.fail {
		return nil, errors.New("model unavailable")
	}
	if strings.Contains(messages[0].Content, "Extract every") {
		var in struct{ Passage string }
		if err := json.Unmarshal([]byte(messages[1].Content), &in); err != nil {
			return nil, err
		}
		rules := []Rule{}
		for _, p := range strings.Split(in.Passage, "\n\n") {
			if strings.HasPrefix(p, "退款") {
				rules = append(rules, Rule{"会员", "退款期限", "常规订单", p, p})
			}
		}
		out, _ := json.Marshal(map[string]any{"rules": rules, "context_only": []string{"无关条款。"}})
		return &types.ChatResponse{Content: string(out)}, nil
	}
	var in struct {
		A Rule `json:"rule_a"`
		B Rule `json:"rule_b"`
	}
	if err := json.Unmarshal([]byte(messages[1].Content), &in); err != nil {
		return nil, err
	}
	return &types.ChatResponse{Content: testProof(in.A.Quote, in.B.Quote, "", "")}, nil
}

type unusedChatMethods interface{ chat.Chat }
type modelService struct {
	interfaces.ModelService
	model chat.Chat
}

func (m modelService) GetChatModel(context.Context, string) (chat.Chat, error) { return m.model, nil }
func fixtureDatabase(t *testing.T) (*gorm.DB, *types.KnowledgeBase) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.KnowledgeBase{}, &types.Knowledge{}, &types.Chunk{}, &types.WikiPage{}))
	ddl, err := os.ReadFile("../../../migrations/sqlite/000055_knowledge_conflicts.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	ddl, err = os.ReadFile("../../../migrations/sqlite/000056_conflict_proofs.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	k := &types.KnowledgeBase{ID: "kb", TenantID: 1, SummaryModelID: "model"}
	require.NoError(t, db.Create(k).Error)
	return db, k
}

func TestScanDecisionAndRecovery(t *testing.T) {
	ctx := context.Background()
	db, k := fixtureDatabase(t)
	texts := []string{"退款期限为七天。\n\n无关条款。", "退款期限为三天。"}
	for i, id := range []string{"a", "b"} {
		require.NoError(t, db.Create(&types.Knowledge{ID: id, TenantID: 1, KnowledgeBaseID: k.ID, Title: id, EnableStatus: "enabled", ParseStatus: "completed"}).Error)
		require.NoError(t, db.Create(&types.Chunk{ID: id, SeqID: int64(i + 1), TenantID: 1, KnowledgeBaseID: k.ID, KnowledgeID: id, Content: texts[i], ChunkType: "text", IsEnabled: true}).Error)
	}
	model := &fixtureChat{}
	queue := &recordedQueue{}
	svc := New(db, modelService{model: model}, queue)
	scan := func() Overview {
		t.Helper()
		_, err := svc.Start(ctx, k)
		require.NoError(t, err)
		require.NoError(t, svc.Handle(ctx, queue.task))
		v, err := svc.Overview(ctx, k, 1)
		require.NoError(t, err)
		return v
	}
	v := scan()
	require.Equal(t, "completed", v.Scans[0].Status)
	require.Equal(t, 2, v.Scans[0].Processed)
	require.Len(t, v.Cases, 1)
	item := v.Cases[0]
	outsider := *k
	outsider.TenantID++
	isolated, err := svc.Overview(ctx, &outsider, 1)
	require.NoError(t, err)
	require.Empty(t, isolated.Cases)
	require.Empty(t, isolated.Scans)
	require.ErrorIs(t, svc.Decide(ctx, &outsider, item.ID, "other", "keep_b", 1), ErrStale)
	require.Equal(t, "pending", item.Status)
	require.Equal(t, 4, model.calls)
	// Discard the first source; independent text in its second paragraph remains available.
	action := "keep_a"
	if item.SourceA == "a" {
		action = "keep_b"
	}
	require.NoError(t, svc.Decide(ctx, k, item.ID, "reviewer", action, 1))
	require.NoError(t, svc.Decide(ctx, k, item.ID, "reviewer", action, 1))
	require.ErrorIs(t, svc.Decide(ctx, k, item.ID, "other", "no_conflict", 1), ErrStale)
	history, err := svc.History(ctx, k, item.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	policy, err := LoadRestrictions(ctx, db, []string{k.ID})
	require.NoError(t, err)
	filtered, changed := policy.Chunk(&types.Chunk{ID: "a", KnowledgeID: "a", KnowledgeBaseID: k.ID, ChunkType: "text", Content: texts[0]})
	require.True(t, changed)
	require.Equal(t, "无关条款。", filtered.Content)
	v = scan()
	require.Equal(t, 4, model.calls)
	require.Equal(t, action, v.Cases[0].Status)
	require.NoError(t, svc.Decide(ctx, k, item.ID, "reviewer", "undo", 2))
	policy, err = LoadRestrictions(ctx, db, []string{k.ID})
	require.NoError(t, err)
	require.Empty(t, policy)
	require.NoError(t, svc.Enable(ctx, k, true))
	_, err = svc.Start(ctx, k)
	require.NoError(t, err)
	require.NoError(t, db.Model(&types.Chunk{}).Where("id='a'").Update("content", "退款期限变为五天。").Error)
	require.NoError(t, svc.Handle(ctx, queue.task))
	v, err = svc.Overview(ctx, k, 1)
	require.NoError(t, err)
	require.Equal(t, "superseded", v.Scans[0].Status)
	require.Equal(t, "stale", v.Cases[0].Status)
	require.NoError(t, svc.schedule(ctx))
	model.fail = true
	require.NoError(t, svc.Handle(ctx, queue.task))
	v, err = svc.Overview(ctx, k, 1)
	require.NoError(t, err)
	require.Equal(t, "failed", v.Scans[0].Status)
	model.fail = false
	v = scan()
	require.Equal(t, "completed", v.Scans[0].Status)
	require.Len(t, v.Cases, 2)
	require.Equal(t, "pending", v.Cases[0].Status)
}

func TestFAQAndWikiScanSources(t *testing.T) {
	db, k := fixtureDatabase(t)
	k.IndexingStrategy.WikiEnabled = true
	require.NoError(t, db.Save(k).Error)
	require.NoError(t, db.Create(&types.Knowledge{ID: "faq", TenantID: 1, KnowledgeBaseID: k.ID, Type: "faq", EnableStatus: "enabled"}).Error)
	q := &types.Chunk{ID: "question", SeqID: 1, TenantID: 1, KnowledgeBaseID: k.ID, KnowledgeID: "faq", ChunkType: "faq", Content: "index-only"}
	require.NoError(t, q.SetFAQMetadata(&types.FAQChunkMetadata{StandardQuestion: "如何退款？", Answers: []string{"七天内申请。"}}))
	require.NoError(t, db.Create(q).Error)
	require.NoError(t, db.Create(&types.WikiPage{ID: "page", Title: "退款说明", Slug: "refunds", TenantID: 1, KnowledgeBaseID: k.ID, Status: "published", Content: "原文", ChunkRefs: types.StringArray{"question"}}).Error)
	require.NoError(t, db.Create(&types.WikiPage{ID: "draft", Slug: "draft", TenantID: 1, KnowledgeBaseID: k.ID, Status: "draft", Content: "草稿"}).Error)
	var sources []document
	svc := New(db, nil, nil)
	require.NoError(t, svc.walkDocuments(context.Background(), *k, func(total int64) error { require.EqualValues(t, 2, total); return nil }, func(d document) error { sources = append(sources, d); return nil }))
	require.Equal(t, "如何退款？\n七天内申请。", sources[0].text)
	require.Equal(t, "refunds", sources[1].Slug)
	require.Contains(t, sources[1].Chunks, "question")
}

type replyModel struct {
	unusedChatMethods
	replies []string
}

func (m *replyModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	if len(m.replies) == 0 {
		return nil, errors.New("unexpected extra model call")
	}
	text := m.replies[0]
	m.replies = m.replies[1:]
	return &types.ChatResponse{Content: text}, nil
}
func testProof(a, b, name, state string) string {
	refs := []Citation{{Evidence: "a/0", Quote: a}, {Evidence: "b/1", Quote: b}}
	p := Proof{Checks: map[string]Finding{}, Reason: "期限不同", Suggestion: &Suggestion{Action: "keep_a", Reason: "审批意见", Scope: "常规订单", Citations: refs}}
	for _, key := range obligations {
		value := "yes"
		if key == name {
			value = state
		}
		p.Checks[key] = Finding{value, key, refs}
	}
	raw, _ := json.Marshal(p)
	return string(raw)
}

func TestProofRequiresIndependentReviewAndValidQuotes(t *testing.T) {
	a := Side{Passage: "甲", Rule: Rule{Quote: "甲"}}
	b := Side{Passage: "乙", Rule: Rule{Quote: "乙"}}
	for _, key := range obligations {
		m := &replyModel{replies: []string{testProof("甲", "乙", "", ""), testProof("甲", "乙", key, "no")}}
		v, err := judge(context.Background(), m, a, b, nil)
		require.NoError(t, err)
		require.False(t, v.Confirmed)
		require.NotEmpty(t, v.Reason)
		require.Empty(t, m.replies)
	}
	m := &replyModel{replies: []string{`{"rules":[{"subject":"会员","field":"退款","conclusion":"免费","quote":"伪造引文"}]}`}}
	_, err := extract(context.Background(), m, document{text: "退款需收费。"})
	require.Error(t, err)
	m.replies = []string{`{"context_only":["甲🙂"],"rules":[{"subject":"会员","field":"退款","conclusion":"收费","quote":"退款需收费。"}]}`}
	rules, err := extract(context.Background(), m, document{text: "甲🙂\n退款需收费。"})
	require.NoError(t, err)
	require.Len(t, rules, 1)
	require.Equal(t, 3, rules[0].Start)
	require.Equal(t, 9, rules[0].End)
}
