package conflict

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func proofWithScore(t *testing.T, proof, score string) string {
	t.Helper()
	if score == "" {
		return proof
	}
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(proof), &fields))
	fields["confidence"] = json.RawMessage(score)
	b, err := json.Marshal(fields)
	require.NoError(t, err)
	return string(b)
}

func TestProofConfidenceRequiresTwoValidScoresAndGroundedChecks(t *testing.T) {
	a, b := testSide("a", "收费"), testSide("b", "免费")
	valid := testProof(a.Quote, b.Quote, "", "")
	low := `{"score":0,"reason":"初判有疑问"}`
	high := `{"score":1,"reason":"复核明确"}`
	for _, tc := range []struct {
		name, assess, review, reviewProof, outcome string
		want                                       *ModelConfidence
	}{
		{"lower_assess", low, high, valid, "confirmed", &ModelConfidence{0, "初判有疑问"}},
		{"lower_review", high, low, valid, "confirmed", &ModelConfidence{0, "初判有疑问"}},
		{"legacy", "", "", valid, "confirmed", nil},
		{"missing_assess", "", high, valid, "confirmed", nil},
		{"missing_review", high, "", valid, "confirmed", nil},
		{"null", low, "null", valid, "confirmed", nil},
		{"wrong_shape", low, "true", valid, "confirmed", nil},
		{"missing_score", low, `{"reason":"缺分"}`, valid, "confirmed", nil},
		{"too_high", low, `{"score":1.2,"reason":"越界"}`, valid, "confirmed", nil},
		{"too_low", low, `{"score":-1,"reason":"越界"}`, valid, "confirmed", nil},
		{"string_score", low, `{"score":"1","reason":"字符串"}`, valid, "confirmed", nil},
		{"overflow", low, `{"score":1e500,"reason":"越界"}`, valid, "confirmed", nil},
		{"empty_reason", low, `{"score":0.9,"reason":" "}`, valid, "confirmed", nil},
		{"ungrounded", high, high, testProof("伪造", b.Quote, "", ""), "insufficient", nil},
		{"excluded", high, high, testProof(a.Quote, b.Quote, "identity", "no"), "excluded", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &replyModel{replies: []string{
				proofWithScore(t, valid, tc.assess), proofWithScore(t, tc.reviewProof, tc.review),
			}}
			result, err := judge(context.Background(), model, a, b, nil)
			require.NoError(t, err)
			require.Equal(t, tc.outcome, result.Proof.Outcome)
			require.Equal(t, tc.want, result.Proof.Confidence)
			require.Empty(t, model.replies)
		})
	}
}

func TestProofConfidencePersistsWithoutReopeningDecision(t *testing.T) {
	ctx := context.Background()
	db, kb := fixtureDatabase(t)
	svc := New(db, nil, nil)
	require.NoError(t, svc.Enable(ctx, kb, false))
	a, b := testSide("a", "收费"), testSide("b", "免费")
	c := atomicCase(kb.ID, a, b)
	run := Scan{ID: c.ScanID, KBID: kb.ID}
	rescan := func(first, second string) {
		t.Helper()
		proof := testProof(a.Quote, b.Quote, "", "")
		model := &replyModel{replies: []string{proofWithScore(t, proof, first), proofWithScore(t, proof, second)}}
		result, err := judge(ctx, model, a, b, nil)
		require.NoError(t, err)
		c.Details.Proof = result.Proof
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			return reconcile(tx, run, &scanResult{cases: []Case{c}, docs: snapshotOf(a, b)})
		}))
	}
	rescan("", "")
	originalSuggestion := suggestionKey(c)
	require.NoError(t, svc.Decide(ctx, kb, c.ID, "reviewer", "keep_a", 1))
	rescan(`{"score":0.95,"reason":"范围明确"}`, `{"score":0.85,"reason":"期限适用范围略有差异"}`)
	page, err := svc.Overview(ctx, kb, 1)
	require.NoError(t, err)
	require.Len(t, page.Cases, 1)
	item := page.Cases[0]
	require.Equal(t, &ModelConfidence{0.85, "期限适用范围略有差异"}, item.Details.Proof.Confidence)
	require.Equal(t, originalSuggestion, suggestionKey(item))
	require.EqualValues(t, 2, item.Revision)
	require.Equal(t, "keep_a", item.Status)
}
