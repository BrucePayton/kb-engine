package conflict

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestMeasurementCandidateBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name, a, b string
		want       bool
	}{
		{"different length", "总厚度≤１．５厘米", "厚度应低于１４毫米", true},
		{"equivalent length", "总厚度≤１．５厘米", "厚度应低于１５毫米", false},
		{"negative value", "总厚度改变量-1毫米", "厚度变化上限+1毫米", true},
		{"different dimensions", "总厚度2厘米", "厚度3分钟", false},
		{"equivalent time", "时限0.5天", "时限12小时", false},
		{"working days", "时限1天（工作日）", "时限24分钟", false},
		{"unrelated field", "厚度未知。长度为2厘米", "厚度3毫米", false},
		{"ambiguous quantities", "厚度2厘米，长度5厘米", "厚度3毫米", false},
		{"rate", "厚度变化2厘米/小时", "厚度3毫米", false},
		{"number formatting", "厚度1,200毫米", "厚度3毫米", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := testSide("a", tt.a), testSide("b", tt.b)
			a.Field, b.Field = "总厚度与时限", "板件厚度及时限"
			cues := []recallCues{recallKeys(a), recallKeys(b)}
			postings := map[cue][]int{}
			for i, keys := range cues {
				for k := range keys {
					postings[k] = append(postings[k], i)
				}
			}
			matches := func() bool {
				pairs, _ := candidatesFor(1, []Side{a, b}, cues, postings, []bool{true, true}, []string{"a", "b"})
				return slices.ContainsFunc(pairs, func(p candidate) bool {
					return slices.Contains(p.reasons, "measurement")
				})
			}
			require.Equal(t, tt.want, matches())
			b.Document = a.Document
			require.False(t, matches())
		})
	}
}

func TestScanRecallsDifferentUnitsForProof(t *testing.T) {
	ctx := context.Background()
	db, kb := fixtureDatabase(t)
	rules := []Rule{
		{Subject: "甲", Field: "合同总时限", Quote: "合同总时限１．５小时。", Conclusion: "１．５小时"},
		{Subject: "乙", Field: "时限指标", Quote: "时限指标120分钟。", Conclusion: "120分钟"},
	}
	var replies []string
	for i, r := range rules {
		id := strconv.Itoa(i)
		require.NoError(t, db.Create(&types.Knowledge{ID: id, TenantID: kb.TenantID, KnowledgeBaseID: kb.ID, Title: id,
			EnableStatus: "enabled", ParseStatus: "completed"}).Error)
		require.NoError(t, db.Create(&types.Chunk{ID: id, SeqID: int64(i + 1), TenantID: kb.TenantID,
			KnowledgeBaseID: kb.ID, KnowledgeID: id, ChunkType: "text", IsEnabled: true, Content: r.Quote}).Error)
		data, err := json.Marshal([]Rule{r})
		require.NoError(t, err)
		replies = append(replies, string(data))
	}
	// IDs are enough to bind the model's citations to their server-side quotes.
	replies = append(replies, testProof("", "", "", ""), testProof("", "", "condition_overlap", "no"))
	model := &replyModel{replies: replies}
	queue := &recordedQueue{}
	svc := New(db, modelService{model: model}, queue)
	_, err := svc.Start(ctx, kb)
	require.NoError(t, err)
	require.NoError(t, svc.Handle(ctx, queue.task))
	page, err := svc.Overview(ctx, kb, 1)
	require.NoError(t, err)
	require.Equal(t, "completed", page.Scans[0].Status)
	require.Empty(t, model.replies)
	require.Empty(t, page.Cases)
	report, err := svc.ScanReport(ctx, kb, page.Scans[0].ID)
	require.NoError(t, err)
	diagnostics := report.Diagnostics
	require.Len(t, diagnostics.Comparisons, 1)
	require.Equal(t, []string{"measurement"}, diagnostics.Comparisons[0].Recall)
	require.Equal(t, "excluded", diagnostics.Comparisons[0].Outcome)

	// A pre-upgrade baseline must reconsider numeric pairs. The proof cache
	// remains usable since changing the recall channel does not change evidence.
	const priorBaseline = "UPDATE conflict_scopes SET baseline=replace(baseline, 'measurement-v1/', '') WHERE kb_id=?"
	require.NoError(t, db.Exec(priorBaseline, kb.ID).Error)
	next, err := svc.Start(ctx, kb)
	require.NoError(t, err)
	require.NoError(t, svc.Handle(ctx, queue.task))
	next, err = svc.ScanReport(ctx, kb, next.ID)
	require.NoError(t, err)
	require.Equal(t, "completed", next.Status)
	require.Equal(t, 1, next.Diagnostics.Excluded)
}
