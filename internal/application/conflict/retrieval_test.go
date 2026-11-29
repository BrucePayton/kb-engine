package conflict

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRetrievalRestrictions(t *testing.T) {
	original := Side{Source: Source{ID: "c", Document: "doc", Kind: "text", Offset: 12}, Rule: Rule{Quote: "退款期限七天。"}, Start: 0, End: 7}
	faq := Side{Source: Source{ID: "q", Document: "faq-doc", Kind: "faq"}}
	wiki := Side{Source: Source{ID: "w", Document: "w", Kind: "wiki"}, Rule: Rule{Quote: "七天。"}}
	p := Restrictions{"kb": {{lost: original}, {lost: faq}, {lost: wiki}}}
	for _, tc := range []struct{ kb, id, doc, kind, content, want string }{
		{"kb", "parent", "doc", "parent_text", "退款期限七天。\n\n服务时间全天。", "服务时间全天。"},
		{"kb", "q", "faq-doc", "faq", "常见问题", ""},
		{"kb", "q2", "faq-doc", "faq", "另一个问题", "另一个问题"},
		{"kb", "x", "doc", "summary", "概括被舍弃的规则", ""},
		{"other", "q", "faq-doc", "faq", "另库", "另库"},
	} {
		row := &types.Chunk{ID: tc.id, KnowledgeID: tc.doc, KnowledgeBaseID: tc.kb, ChunkType: tc.kind, Content: tc.content}
		got, _ := p.Chunk(row)
		if tc.want == "" {
			require.Nil(t, got)
		} else {
			require.Equal(t, tc.want, got.Content)
		}
		require.Equal(t, tc.content, row.Content)
	}
	require.Nil(t, p.Page(&types.WikiPage{ID: "derived", KnowledgeBaseID: "kb", ChunkRefs: types.StringArray{"c"}, Content: "转述"}))
	page := p.Page(&types.WikiPage{ID: "w", KnowledgeBaseID: "kb", Content: "七天。\n\n服务时间全天。", Summary: "七天。"})
	require.Equal(t, "服务时间全天。", page.Content)
	require.Empty(t, page.Summary)
	require.False(t, p.Graph("kb", "doc"))
	require.True(t, p.Graph("other", "doc"))
}

func TestUniqueWikiTranscript(t *testing.T) {
	original := Side{Source: Source{ID: "chunk", Document: "doc", Kind: "text"}, Rule: Rule{Quote: "退款期限七天。", Conclusion: "七天"}}
	wiki := original
	wiki.Source = Source{ID: "page", Kind: "wiki", Refs: []string{"doc"}}
	novel := wiki
	novel.Quote = "退款期限九天。"
	novel.Conclusion = "九天"
	require.Equal(t, []Side{original, novel}, dropTranscripts([]Side{original, wiki, novel}))
}

func TestMultipleDecisionsKeepOtherWikiParagraphs(t *testing.T) {
	page := &types.WikiPage{ID: "wiki", KnowledgeBaseID: "kb", Content: "旧规则。旧费用。\n\n继续有效。"}
	a := Side{Source: Source{ID: page.ID, Kind: "wiki"}, Rule: Rule{Quote: "旧规则。"}}
	b := a
	b.Quote = "旧费用。"
	b.Start = 4
	p := Restrictions{"kb": {{lost: a}, {lost: b}}}
	require.Equal(t, "继续有效。", p.Page(page).Content)
	// Both occurrences are valid source text; the decision binds the second one.
	span, ok := paragraphRange([]rune("七天。\n\n七天。"), "七天。", 5)
	require.True(t, ok)
	require.Equal(t, "七天。", omitRanges("七天。\n\n七天。", []interval{span}))
}
