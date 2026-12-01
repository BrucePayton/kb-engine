package conflict

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func testSide(id, quote string) Side {
	return Side{Source: Source{ID: id, Document: id, Kind: "text", Version: "v1"}, Rule: Rule{"会员", "收费", "普通订单", quote, quote}, Passage: quote, End: len([]rune(quote))}
}
func atomicCase(kb string, a, b Side) Case {
	return Case{ID: digest(a.ID, b.ID), KBID: kb, KeyA: digest(a.ID), KeyB: digest(b.ID), SourceA: a.ID, SourceB: b.ID, SideA: a, SideB: b, Status: "pending", Revision: 1, ScanID: "v1",
		Details: CaseDetails{Proof: Proof{Outcome: "confirmed", Suggestion: &Suggestion{Action: "keep_a", Reason: "原文", Scope: "普通订单", Citations: []Citation{{Evidence: "a/0", SourceID: a.ID, Version: a.Version, Quote: a.Quote}, {Evidence: "b/1", SourceID: b.ID, Version: b.Version, Quote: b.Quote}}}}}}
}
func snapshotOf(sides ...Side) snapshot {
	docs := snapshot{}
	for _, s := range sides {
		key := documentKey(s.Source)
		docs[key] = append(docs[key], document{s.Source, s.Passage})
	}
	docs.sort()
	return docs
}
func TestRebindSwappedSourcesAndPreserveHistory(t *testing.T) {
	ctx := context.Background()
	db, k := fixtureDatabase(t)
	svc := New(db, nil, nil)
	require.NoError(t, svc.Enable(ctx, k, false))
	a, b := testSide("a", "收费十元"), testSide("b", "免收费用")
	c := atomicCase(k.ID, a, b)
	run := Scan{ID: "v1", KBID: k.ID}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return reconcile(tx, run, &scanResult{cases: []Case{c}, docs: snapshotOf(a, b)})
	}))
	require.NoError(t, svc.Decide(ctx, k, c.ID, "reviewer", "keep_a", 1))
	a.ID = "newchunk"
	a.Title = "new title"
	a.Version = "v2"
	next := atomicCase(k.ID, b, a)
	next.ScanID = "v2"
	res := scanResult{cases: []Case{next}, docs: snapshotOf(a, b)}
	run.ID = "v2"
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return reconcile(tx, run, &res) }))
	v, err := svc.Overview(ctx, k, 1)
	require.NoError(t, err)
	require.Len(t, v.Cases, 1)
	got := v.Cases[0]
	require.Equal(t, c.ID, got.ID)
	require.Equal(t, "keep_a", got.Status)
	require.Equal(t, "newchunk", got.SideA.ID)
	require.Equal(t, "keep_b", got.Details.Proof.Suggestion.Action)
	require.Len(t, got.Details.Aliases, 1)
	require.Greater(t, got.Revision, int64(2))
	require.Equal(t, 1, res.diagnostics.Rebound)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return reconcile(tx, run, &scanResult{docs: res.docs}) }))
	require.NoError(t, db.First(&got, "id=?", c.ID).Error)
	require.Equal(t, "keep_a", got.Status)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return reconcile(tx, run, &scanResult{docs: snapshotOf(a), unavailable: map[string]bool{b.Document: true}})
	}))
	require.NoError(t, db.First(&got, "id=?", c.ID).Error)
	require.Equal(t, "unavailable", got.Details.Reconciliation)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return reconcile(tx, run, &scanResult{docs: snapshotOf(a)}) }))
	require.NoError(t, db.First(&got, "id=?", c.ID).Error)
	require.Equal(t, "source_removed", got.Details.Reconciliation)
	require.Equal(t, "stale", got.Status)
	history, err := svc.History(ctx, k, c.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
}
func TestGroupAdoptionAtomicRetryAndUndo(t *testing.T) {
	db, k := fixtureDatabase(t)
	ctx := context.Background()
	s := New(db, nil, nil)
	require.NoError(t, s.Enable(ctx, k, false))
	a, b, c := testSide("a", "收费"), testSide("b", "免费"), testSide("c", "免费")
	run := Scan{KBID: k.ID, ID: "v1"}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return reconcile(tx, run, &scanResult{cases: []Case{atomicCase(k.ID, a, b), atomicCase(k.ID, a, c)}, docs: snapshotOf(a, b, c)})
	}))
	page, err := s.Groups(ctx, k, 1, "")
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)
	require.Len(t, page.Groups, 1)
	require.Len(t, page.Topics, 1)
	filtered, err := s.Groups(ctx, k, 1, "missing")
	require.NoError(t, err)
	require.Empty(t, filtered.Groups)
	g := page.Groups[0]
	require.Len(t, g.Cases, 2)
	m := []Member{}
	for _, c := range g.Cases {
		m = append(m, Member{c.ID, c.Revision, c.SuggestionID})
	}
	bad := append([]Member(nil), m...)
	bad[1].Revision++
	require.ErrorIs(t, s.Adopt(ctx, k, g.ID, "user", bad), ErrStale)
	var n int64
	require.NoError(t, db.Model(&Decision{}).Count(&n).Error)
	require.Zero(t, n)
	foreign := *k
	foreign.TenantID++
	require.ErrorIs(t, s.Adopt(ctx, &foreign, g.ID, "user", m), ErrStale)
	for range 2 {
		require.NoError(t, s.Adopt(ctx, k, g.ID, "user", m))
	}
	require.NoError(t, db.Model(&Decision{}).Where("suggestion_id<>''").Count(&n).Error)
	require.EqualValues(t, 2, n)
	require.NoError(t, s.Decide(ctx, k, m[0].CaseID, "user", "undo", 2))
	require.ErrorIs(t, s.Adopt(ctx, k, g.ID, "user", m), ErrStale)
	var kept []Case
	require.NoError(t, db.Where("status='keep_a'").Find(&kept).Error)
	require.Len(t, kept, 1)
}

type supplementModel struct {
	unusedChatMethods
	calls int
}

func (m *supplementModel) Chat(_ context.Context, in []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	r := testProof("A条款", "B条款", "context_complete", "unknown")
	if strings.Contains(in[1].Content, "定义补充") {
		var p Proof
		if err := json.Unmarshal([]byte(testProof("A条款", "B条款", "", "")), &p); err != nil {
			return nil, err
		}
		var payload struct {
			Blocks []evidenceBlock `json:"blocks"`
		}
		if err := json.Unmarshal([]byte(in[1].Content), &payload); err != nil {
			return nil, err
		}
		for _, block := range payload.Blocks {
			if block.Text == "定义补充" {
				f := p.Checks["context_complete"]
				f.Citations[0] = Citation{Evidence: block.ID, Quote: block.Text}
				p.Checks["context_complete"] = f
			}
		}
		out, _ := json.Marshal(p)
		r = string(out)
	}
	return &types.ChatResponse{Content: r}, nil
}
func TestFrozenEvidenceSupplementAndForgedQuote(t *testing.T) {
	a, b := testSide("a", "A条款"), testSide("b", "B条款")
	neighbor := a
	neighbor.ID = "next"
	neighbor.Offset = a.End
	neighbor.Passage = "定义补充"
	m := &supplementModel{}
	v, err := judge(context.Background(), m, a, b, snapshotOf(a, b, neighbor))
	require.NoError(t, err)
	require.True(t, v.Confirmed)
	require.Equal(t, 3, m.calls)
	cite := v.Proof.Checks["context_complete"].Citations[0]
	require.Equal(t, "next", cite.SourceID)
	require.Equal(t, "v1", cite.Version)
	require.Equal(t, 4, cite.End)
	v, err = judge(context.Background(), &replyModel{replies: []string{testProof("伪造", "B条款", "", "")}}, a, b, nil)
	require.NoError(t, err)
	require.Equal(t, "insufficient", v.Proof.Outcome)
	require.Nil(t, v.Proof.Suggestion)
}
func TestAliasScopeAndNumericRecall(t *testing.T) {
	a, b := testSide("a", "产品额度为11%"), testSide("b", "减价上限26%")
	a.Subject = "通用规范"
	a.Aliases = []string{"平板"}
	b.Subject = "平板"
	b.Field = "减价上限"
	a.Scope = "门店"
	b.Scope = "门店"
	a.General = true
	cues := []recallCues{recallKeys(a), recallKeys(b)}
	buckets := map[cue][]int{}
	for i, keys := range cues {
		for k := range keys {
			buckets[k] = append(buckets[k], i)
		}
	}
	hits, n := candidatesFor(1, []Side{a, b}, cues, buckets, []bool{true, true}, []string{"a", "b"})
	require.Zero(t, n)
	require.Len(t, hits, 1)
	for _, reason := range []string{"scope", "entity", "unit"} {
		require.Contains(t, hits[0].reasons, reason)
	}
}
func TestSourceSplitAcrossNewChunks(t *testing.T) {
	old := testSide("x", "原始条款")
	a, b := old, old
	a.ID = "1"
	a.Passage = "前文原始"
	b.ID = "2"
	b.Offset = 4
	b.Passage = "条款后文"
	require.Equal(t, "split", sourceState(old, snapshotOf(a, b), nil))
}

func TestCoverageOnlyAppendsRulesFromMissedLines(t *testing.T) {
	first := `{"rules":[{"subject":"账户","field":"费用","condition":"白天","conclusion":"免费","quote":"日间免费。"}]}`
	supplement := `{"rules":[{"subject":"账户","field":"收费","condition":"日间","conclusion":"零元","quote":"日间免费。"},{"subject":"账户","field":"费用","condition":"夜间","conclusion":"两元","quote":"夜间两元。"}]}`
	m := &replyModel{replies: []string{first, supplement}}
	ex, err := extractRules(context.Background(), m, document{text: "日间免费。\n夜间两元。"})
	require.NoError(t, err)
	require.Len(t, ex.Sides, 2)
	require.Equal(t, 1, ex.Supplements)
	require.Zero(t, ex.Uncovered)
	require.Equal(t, 6, ex.Sides[1].Start)
}
func TestRebindPreservesComparisonOperators(t *testing.T) {
	a := testSide("a", "满足条件可退款")
	b := a
	a.Condition = "amount < 500"
	b.Condition = "amount > 500"
	require.False(t, related(a, b))
}
