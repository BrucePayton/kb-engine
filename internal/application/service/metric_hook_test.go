package service

import (
	"math"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestHookMetric_PreservesTrueRankForUnmatchedResults(t *testing.T) {
	got := hookRetrievalMetrics(t, &types.QAPair{
		PIDs: []int{42}, Passages: []string{"Nightly lodging limit is 650 yuan."},
	}, []*types.SearchResult{
		{Content: "Office procurement"},
		{Content: "Vacation approval"},
		{Content: ""},
		{Content: "lodging limit is 650 yuan"},
	})
	require.InDelta(t, 0.25, got.MRR, 1e-9)
	require.InDelta(t, 0.25, got.Precision, 1e-9)
	require.Zero(t, got.NDCG3)
	require.Greater(t, got.NDCG10, 0.0)
	require.Less(t, got.NDCG10, 1.0)
}

func TestHookMetric_NoRelevantResults(t *testing.T) {
	got := hookRetrievalMetrics(t, &types.QAPair{
		PIDs: []int{-1, 42}, Passages: []string{"Lodging limits", "Meal limits"},
	}, []*types.SearchResult{{Content: "Office procurement"}, nil, {Content: ""}})
	require.Equal(t, types.RetrievalMetrics{}, got)
}

func TestHookMetric_RepeatedPassageKeepsLaterRanks(t *testing.T) {
	got := hookRetrievalMetrics(t, &types.QAPair{
		PIDs: []int{42, 84}, Passages: []string{"Nightly lodging limit is 650 yuan.", "Daily meal limit is 120 yuan."},
	}, []*types.SearchResult{
		{ID: "lodging-1", Content: "Nightly lodging limit"},
		{ID: "noise", Content: "Office procurement"},
		{ID: "lodging-2", Content: "lodging limit is 650 yuan"},
		{ID: "meals", Content: "meal limit is 120 yuan"},
	})
	require.InDelta(t, 0.5, got.Precision, 1e-9)
	require.InDelta(t, 1.0, got.Recall, 1e-9)
	require.InDelta(t, 1.0, got.MRR, 1e-9)
	ideal := 1 + 1/math.Log2(3)
	require.InDelta(t, 1/ideal, got.NDCG3, 1e-9)
	require.InDelta(t, (1+1/math.Log2(5))/ideal, got.NDCG10, 1e-9)
}

func hookRetrievalMetrics(t *testing.T, qa *types.QAPair, results []*types.SearchResult) types.RetrievalMetrics {
	t.Helper()
	hook := NewHookMetric(1)
	hook.recordInit(0)
	hook.recordQaPair(0, qa)
	hook.recordRerankResult(0, results)
	hook.recordFinish(0)
	result := hook.MetricResult()
	require.NotNil(t, result)
	return result.RetrievalMetrics
}
