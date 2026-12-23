package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupEvalWikiPagesTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	err := db.Exec(`CREATE TABLE wiki_pages (
		id TEXT PRIMARY KEY,
		knowledge_base_id TEXT,
		slug TEXT,
		title TEXT,
		page_type TEXT,
		summary TEXT,
		content TEXT,
		source_refs TEXT,
		status TEXT,
		deleted_at DATETIME
	);`).Error
	require.NoError(t, err)
}

func TestEvalContextBatch_FetchesExplicitAndAgentStepWikiPages(t *testing.T) {
	db := setupEvalContextTestDB(t)
	setupEvalWikiPagesTable(t, db)

	now := time.Now().UTC()
	require.NoError(t, db.Exec(`INSERT INTO sessions (id, tenant_id) VALUES ('sess-wiki', 10000)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO messages
		(id, session_id, request_id, content, role, is_completed, created_at)
		VALUES ('u-wiki', 'sess-wiki', 'req-wiki', '差旅知识中心有哪些规定？', 'user', 1, ?)`, now).Error)

	agentStepsJSON := `[{
		"iteration": 0,
		"tool_calls": [
			{
				"id": "tc-1",
				"name": "wiki_read_page",
				"result": {
					"success": true,
					"output": "Wiki page loaded",
					"data": {
						"pages": [
							{"wiki_page_id": "wp-101", "slug": "travel-overview"},
							{"wiki_page_id": "wp-102", "slug": "hotel-standard"}
						]
					}
				}
			}
		]
	}]`
	require.NoError(t, db.Exec(`INSERT INTO messages
		(id, session_id, request_id, content, role, agent_steps, is_completed, created_at)
		VALUES ('a-wiki', 'sess-wiki', 'req-wiki', '依据差旅总览页面，住宿标准为一线城市 600 元/晚。', 'assistant', ?, 1, ?)`,
		agentStepsJSON, now).Error)

	require.NoError(t, db.Exec(`INSERT INTO wiki_pages
		(id, knowledge_base_id, slug, title, page_type, summary, content, source_refs, status)
		VALUES
		('wp-101', 'kb-wiki-1', 'travel-overview', '差旅制度总览', 'topic', '差旅核心摘要', '出差住宿需提前申请。', '["doc-1|差旅制度"]', 'active'),
		('wp-102', 'kb-wiki-1', 'hotel-standard', '住宿标准细则', 'entity', '住宿上限', '一线城市住宿上限 600 元/晚。', '[]', 'active')`).Error)

	resp := requestEvalContext(
		t,
		db,
		evalContextTestToken,
		"Bearer "+evalContextTestToken,
		"1.0",
		map[string]any{
			"assistant_message_id": "a-wiki",
			"user_message_id":      "u-wiki",
			"wiki_page_ids":        []string{"wp-102", "wp-missing", "wp-101"},
		},
	)
	require.Equal(t, http.StatusOK, resp.Code)

	var body struct {
		QAMode             string             `json:"qa_mode"`
		WikiPages          []EvalWikiPageItem `json:"wiki_pages"`
		MissingWikiPageIDs []string           `json:"missing_wiki_page_ids"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, "agent", body.QAMode)
	require.Equal(t, []string{"wp-missing"}, body.MissingWikiPageIDs)
	require.Len(t, body.WikiPages, 2)
	require.Equal(t, "wp-102", body.WikiPages[0].PageID)
	require.Contains(t, body.WikiPages[0].RenderedText, "# Wiki: 住宿标准细则 (hotel-standard)")
	require.Contains(t, body.WikiPages[0].RenderedText, "一线城市住宿上限 600 元/晚。")
	require.Equal(t, "wp-101", body.WikiPages[1].PageID)
	require.Equal(t, []string{"doc-1"}, body.WikiPages[1].SourceKnowledgeIDs)

	respFallback := requestEvalContext(
		t,
		db,
		evalContextTestToken,
		"Bearer "+evalContextTestToken,
		"1.0",
		map[string]any{
			"assistant_message_id": "a-wiki",
		},
	)
	require.Equal(t, http.StatusOK, respFallback.Code)
	var fallbackBody struct {
		WikiPages          []EvalWikiPageItem `json:"wiki_pages"`
		MissingWikiPageIDs []string           `json:"missing_wiki_page_ids"`
	}
	require.NoError(t, json.Unmarshal(respFallback.Body.Bytes(), &fallbackBody))
	require.Empty(t, fallbackBody.MissingWikiPageIDs)
	require.Len(t, fallbackBody.WikiPages, 2)
	require.Equal(t, "wp-101", fallbackBody.WikiPages[0].PageID)
	require.Equal(t, "wp-102", fallbackBody.WikiPages[1].PageID)

	tooMany := make([]string, 201)
	for i := range tooMany {
		tooMany[i] = "wp-x"
	}
	respTooMany := requestEvalContext(
		t,
		db,
		evalContextTestToken,
		"Bearer "+evalContextTestToken,
		"1.0",
		map[string]any{
			"assistant_message_id": "a-wiki",
			"wiki_page_ids":        tooMany,
		},
	)
	require.Equal(t, http.StatusBadRequest, respTooMany.Code)
}
