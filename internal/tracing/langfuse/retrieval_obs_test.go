package langfuse

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSummarizeRetrieveOutput_countsAndPreviews(t *testing.T) {
	out := SummarizeRetrieveOutput([]*types.RetrieveResult{
		{
			RetrieverEngineType: types.PostgresRetrieverEngineType,
			RetrieverType:       types.VectorRetrieverType,
			Results: []*types.IndexWithScore{
				{ChunkID: "c1", KnowledgeID: "k1", Score: 0.9, Content: "alpha"},
				{ChunkID: "c2", KnowledgeID: "k1", Score: 0.5, Content: "beta"},
			},
		},
		{
			RetrieverEngineType: types.PostgresRetrieverEngineType,
			RetrieverType:       types.KeywordsRetrieverType,
			Results: []*types.IndexWithScore{
				{ChunkID: "c3", KnowledgeID: "k2", Score: 0.7, Content: "gamma"},
			},
		},
	})

	if out["total_hits"] != 3 {
		t.Fatalf("total_hits = %v, want 3", out["total_hits"])
	}
	if out["vector_hits"] != 2 || out["keyword_hits"] != 1 {
		t.Fatalf("vector/keyword hits = %v/%v", out["vector_hits"], out["keyword_hits"])
	}
	hits := out["top_hits"].([]map[string]interface{})
	if len(hits) != 3 || hits[0]["chunk_id"] != "c1" {
		t.Fatalf("unexpected top_hits: %#v", hits)
	}
	if hits[0]["retriever"] != string(types.VectorRetrieverType) ||
		hits[1]["retriever"] != string(types.KeywordsRetrieverType) {
		t.Fatalf("top_hits should retain both retriever groups: %#v", hits)
	}
	if out["top_hits_strategy"] != "round_robin_by_retriever" {
		t.Fatalf("unexpected top_hits strategy: %v", out["top_hits_strategy"])
	}
}

func TestSummarizeRetrieveOutput_doesNotLetOneScoreScaleHideAnotherRetriever(t *testing.T) {
	vector := make([]*types.IndexWithScore, 0, 5)
	keyword := make([]*types.IndexWithScore, 0, 5)
	for i := 0; i < 5; i++ {
		vector = append(vector, &types.IndexWithScore{
			ChunkID:   fmt.Sprintf("vector-%d", i),
			Score:     0.9 - float64(i)*0.1,
			MatchType: types.MatchTypeEmbedding,
		})
		keyword = append(keyword, &types.IndexWithScore{
			ChunkID:   fmt.Sprintf("keyword-%d", i),
			Score:     1.0,
			MatchType: types.MatchTypeKeywords,
		})
	}

	out := SummarizeRetrieveOutput([]*types.RetrieveResult{
		{RetrieverType: types.VectorRetrieverType, Results: vector},
		{RetrieverType: types.KeywordsRetrieverType, Results: keyword},
	})
	hits := out["top_hits"].([]map[string]interface{})
	seen := map[string]bool{}
	for _, hit := range hits {
		seen[hit["retriever"].(string)] = true
	}
	if !seen[string(types.VectorRetrieverType)] || !seen[string(types.KeywordsRetrieverType)] {
		t.Fatalf("top_hits lost a retriever group: %#v", hits)
	}

	groups := out["top_hits_by_retriever"].([]map[string]interface{})
	if len(groups) != 2 {
		t.Fatalf("top_hits_by_retriever groups = %d, want 2", len(groups))
	}
}

func TestSummarizeSearchResults_sortsByScore(t *testing.T) {
	out := SummarizeSearchResults([]*types.SearchResult{
		{ID: "low", Score: 0.2, Content: "low"},
		{ID: "high", Score: 0.9, Content: "high"},
	}, 10)
	hits := out["top_hits"].([]map[string]interface{})
	if len(hits) != 2 || hits[0]["chunk_id"] != "high" {
		t.Fatalf("unexpected hits: %#v", hits)
	}
}

func TestRetrievalPreviewsPreserveImageSourceAndRawVectorScore(t *testing.T) {
	out := SummarizeRetrieveOutput([]*types.RetrieveResult{{
		RetrieverType: types.VectorRetrieverType,
		Results: []*types.IndexWithScore{{
			ChunkID: "image", SourceType: types.ImageSourceType, Score: 0.7, VectorScore: 0.2688,
		}},
	}})
	hit := out["top_hits"].([]map[string]interface{})[0]
	if hit["source_type"] != types.ImageSourceType || hit["vector_score"] != "0.2688" || hit["score"] != "0.7000" {
		t.Fatalf("image identity/raw score lost: %#v", hit)
	}
	groups := out["top_hits_by_retriever"].([]map[string]interface{})
	groupHit := groups[0]["top_hits"].([]map[string]interface{})[0]
	if groupHit["source_type"] != types.ImageSourceType || groupHit["vector_score"] != "0.2688" {
		t.Fatalf("per-retriever image identity/raw score lost: %#v", groupHit)
	}
}

func TestRetrievalSummaries_RankedIDsAndPreviewLimits(t *testing.T) {
	for _, count := range []int{40, 240} {
		t.Run(fmt.Sprintf("%d_hits", count), func(t *testing.T) {
			content := strings.Repeat("测", 160) + "outside preview"
			knowledgeIDs := []string{"doc-z", "doc-a", "doc-m"}
			wantChunks := make([]string, min(count, 200))
			search := make([]*types.SearchResult, 0, count+1)
			retrieve := []*types.RetrieveResult{
				{RetrieverType: types.VectorRetrieverType},
				{RetrieverType: types.KeywordsRetrieverType},
			}
			for rank := count - 1; rank >= 0; rank-- {
				id := fmt.Sprintf("chunk-%03d", rank)
				doc := knowledgeIDs[rank%len(knowledgeIDs)]
				score := float64(count-rank) / float64(count)
				search = append(search, &types.SearchResult{ID: id, KnowledgeID: doc, Content: content, Score: score})
				group := retrieve[rank%len(retrieve)]
				group.Results = append(group.Results, &types.IndexWithScore{ChunkID: id, KnowledgeID: doc, Content: content, Score: score})
				if rank < len(wantChunks) {
					wantChunks[rank] = id
				}
			}
			// A lower-scored duplicate is encountered before the genuine hit in the input.
			search = append([]*types.SearchResult{{ID: "chunk-000", KnowledgeID: "doc-z", Content: content, Score: 0}}, search...)
			retrieve[1].Results = append(retrieve[1].Results, &types.IndexWithScore{ChunkID: "chunk-000", KnowledgeID: "doc-z", Content: content})
			for _, summary := range []struct {
				name string
				run  func() map[string]interface{}
			}{
				{"search", func() map[string]interface{} { return SummarizeSearchResults(search, 0) }},
				{"retrieve", func() map[string]interface{} { return SummarizeRetrieveOutput(retrieve) }},
			} {
				t.Run(summary.name, func(t *testing.T) {
					out := summary.run()
					hits := out["top_hits"].([]map[string]interface{})
					require.Len(t, hits, 25)
					require.Equal(t, "chunk-000", hits[0]["chunk_id"])
					for i, hit := range hits {
						require.Equal(t, i+1, hit["rank"])
						require.Equal(t, strings.Repeat("测", 160)+"...", hit["preview"])
					}
					require.Equal(t, wantChunks, out["chunk_ids"])
					require.Equal(t, knowledgeIDs, out["knowledge_ids"])
				})
			}
		})
	}
}
