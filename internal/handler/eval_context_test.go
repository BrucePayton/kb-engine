package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse/langfusetest"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupEvalContextTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	stmts := []string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, tenant_id INTEGER);`,
		`CREATE TABLE messages (
			id TEXT PRIMARY KEY,
			session_id TEXT,
			request_id TEXT,
			content TEXT,
			role TEXT,
			knowledge_references TEXT,
			agent_steps TEXT,
			is_completed BOOLEAN,
			is_fallback BOOLEAN,
			channel TEXT,
			agent_id TEXT,
			model_id TEXT,
			execution_context TEXT,
			created_at DATETIME,
			deleted_at DATETIME
		);`,
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, title TEXT, file_name TEXT);`,
		`CREATE TABLE chunks (
			id TEXT PRIMARY KEY,
			knowledge_id TEXT,
			knowledge_base_id TEXT,
			content TEXT,
			context_header TEXT,
			chunk_index INTEGER,
			chunk_type TEXT,
			content_revision INTEGER,
			is_enabled BOOLEAN,
			deleted_at DATETIME
		);`,
	}
	for _, sqlStmt := range stmts {
		if err := db.Exec(sqlStmt).Error; err != nil {
			t.Fatalf("exec ddl: %v", err)
		}
	}
	return db
}

const (
	evalContextTestPath        = "/api/v1/internal/eval/context-batch"
	evalFeedbackEventsTestPath = "/api/v1/internal/eval/feedback-events"
	evalContextTestToken       = "synthetic-evaluation-token-fixture"
)

func requestEvalContext(t *testing.T, db *gorm.DB, token, authorization, version string, body any) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	router.POST(evalContextTestPath, NewEvalContextHandlerFromEnv(db).GetContextBatch)
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, evalContextTestPath, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	req.Header.Set("X-Eval-Contract-Version", version)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	return response
}

func requestEvalFeedbackEvents(t *testing.T, db *gorm.DB, token, authorization, version, query string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	router.GET(evalFeedbackEventsTestPath, NewEvalContextHandlerFromEnv(db).GetFeedbackEvents)
	req := httptest.NewRequest(http.MethodGet, evalFeedbackEventsTestPath+query, nil)
	req.Header.Set("Authorization", authorization)
	req.Header.Set("X-Eval-Contract-Version", version)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	return response
}

func setupEvalFeedbackTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Exec(`CREATE TABLE agent_statistics_turns (
		environment TEXT NOT NULL DEFAULT 'test',
		tenant_id INTEGER NOT NULL,
		turn_id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		user_message_id TEXT NOT NULL,
		turn_no INTEGER NOT NULL DEFAULT 1,
		answer_no INTEGER NOT NULL DEFAULT 1,
		feedback_version INTEGER NOT NULL DEFAULT 0,
		payload TEXT NOT NULL DEFAULT '{}',
		session_payload TEXT NOT NULL DEFAULT '{}',
		feedback TEXT NOT NULL DEFAULT '{}',
		updated_at DATETIME NOT NULL
	);`).Error)
}

func insertEvalFeedbackTurn(t *testing.T, db *gorm.DB, id string, version int, updatedAt time.Time, payload string, votes map[string]evalStoredVote) {
	t.Helper()
	if votes == nil {
		votes = map[string]evalStoredVote{}
	}
	feedback, err := json.Marshal(votes)
	require.NoError(t, err)
	require.NoError(t, db.Exec(`INSERT INTO agent_statistics_turns
		(environment, tenant_id, turn_id, session_id, user_message_id, turn_no, answer_no, feedback_version, payload, session_payload, feedback, updated_at)
		VALUES ('test', 10042, ?, 'sess-1', 'u-1', (SELECT COUNT(*) + 1 FROM agent_statistics_turns), 1, ?, ?, '{}', ?, ?)`,
		id, version, payload, string(feedback), updatedAt).Error)
}

func requireEvalContextError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, response.Code, response.Body.String())
	if code == "" {
		return
	}
	require.Equal(t, "1.0", response.Header().Get("X-Eval-Contract-Version"))
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, code, body.Error.Code)
}

func TestEvalContextHandler_SecurityAndContract(t *testing.T) {
	db := setupEvalContextTestDB(t)
	probe := EvalContextBatchRequest{Probe: true}
	validAuth := "Bearer " + evalContextTestToken
	for _, tc := range []struct {
		name, token, auth, version string
		body                       EvalContextBatchRequest
		status                     int
		code                       string
	}{
		{"empty_token", "", validAuth, "", probe, 404, ""},
		{"short_token", strings.Repeat("x", 31), validAuth, "", probe, 404, ""},
		{"missing_bearer", evalContextTestToken, "", "", probe, 401, "UNAUTHORIZED"},
		{"wrong_bearer", evalContextTestToken, "Bearer " + strings.Repeat("x", len(evalContextTestToken)), "", probe, 401, "UNAUTHORIZED"},
		{"unsupported_version", evalContextTestToken, validAuth, "2.0", probe, 400, "UNSUPPORTED_CONTRACT_VERSION"},
		{"oversized_batch", evalContextTestToken, validAuth, "1.0", EvalContextBatchRequest{AssistantMessageID: "a-1", ChunkIDs: make([]string, 201)}, 400, "INVALID_BATCH_SIZE"},
		{"missing_assistant_id", evalContextTestToken, validAuth, "1.0", EvalContextBatchRequest{}, 400, "MISSING_ASSISTANT_MESSAGE_ID"},
		{"not_found_assistant_id", evalContextTestToken, validAuth, "1.0", EvalContextBatchRequest{AssistantMessageID: "non-existent"}, 404, "MESSAGE_NOT_FOUND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireEvalContextError(t, requestEvalContext(t, db, tc.token, tc.auth, tc.version, tc.body), tc.status, tc.code)
		})
	}
	t.Run("probe", func(t *testing.T) {
		response := requestEvalContext(t, db, strings.Repeat("x", 32), "Bearer "+strings.Repeat("x", 32), "1.0", probe)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, "1.0", response.Header().Get("X-Eval-Contract-Version"))
		require.JSONEq(t, `{"contract_version":"1.0","probe":"ok"}`, response.Body.String())
	})
}

func TestEvalContextHandler_ContextBatch(t *testing.T) {
	db := setupEvalContextTestDB(t)
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, db.Exec(`INSERT INTO sessions (id, tenant_id) VALUES ('sess-1', 10042), ('other-session', 10043)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO knowledges (id, title, file_name) VALUES ('doc-1', 'Travel policy', 'travel.pdf')`).Error)
	require.NoError(t, db.Exec(`INSERT INTO chunks
		(id, knowledge_id, knowledge_base_id, content, context_header, chunk_index, chunk_type, content_revision, is_enabled, deleted_at)
		VALUES
		('c-1', 'doc-1', 'kb-1', 'Tier one: 650.', '# Lodging', 1, 'text', 1, 1, ?),
		('c-2', 'doc-1', 'kb-1', 'Tier two: 450.', '# Lodging', 2, 'text', 2, 1, NULL)`, now).Error)

	require.NoError(t, db.Exec(`INSERT INTO messages
		(id, session_id, request_id, content, role, knowledge_references, agent_steps, is_completed, is_fallback, channel, agent_id, model_id, created_at)
		VALUES
		('u-other-session', 'other-session', 'req-1', 'Wrong session', 'user', '[]', '[]', 1, 0, 'feishu', '', '', ?),
		('u-other-request', 'sess-1', 'req-0', 'Wrong request', 'user', '[]', '[]', 1, 0, 'feishu', '', '', ?),
		('a-pending', 'sess-1', 'req-1', 'Streaming', 'assistant', '[]', '[]', 0, 0, 'feishu', '', 'model-1', ?),
		('u-1', 'sess-1', 'req-1', 'What are the lodging limits?', 'user', '[]', '[]', 1, 0, 'feishu', '', '', ?),
		('a-1', 'sess-1', 'req-1', 'Tier one: 650, tier two: 450.', 'assistant', ?, ?, 1, 0, 'feishu', 'agent-kb', 'model-1', ?)`,
		now, now, now, now.Add(time.Second),
		`[{"id":"c-1","knowledge_id":"doc-1","knowledge_base_id":"kb-1","knowledge_title":"Travel policy"},{"id":"c-2","knowledge_id":"doc-1","knowledge_base_id":"kb-1","knowledge_title":"Travel policy"}]`,
		`[{"tool_calls":[{"name":"knowledge_search","result":{"success":true}},{"name":"wiki_read_page","result":{"success":false}}]},{"tool_calls":[{"name":"knowledge_search","result":{"success":true}}]}]`,
		now.Add(2*time.Second)).Error)

	auth := "Bearer " + evalContextTestToken
	t.Run("exact_batch_limit_read_only", func(t *testing.T) {
		require.NoError(t, db.Exec("PRAGMA query_only = ON").Error)
		defer func() { require.NoError(t, db.Exec("PRAGMA query_only = OFF").Error) }()
		ids := make([]string, 200)
		for i := range ids {
			ids[i] = "c-1"
		}
		ids[199] = "c-2"
		response := requestEvalContext(t, db, evalContextTestToken, auth, "1.9", EvalContextBatchRequest{AssistantMessageID: "a-1", ChunkIDs: ids})
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var got struct {
			Chunks []EvalChunkItem `json:"chunks"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
		require.Len(t, got.Chunks, len(ids))
		for i, chunk := range got.Chunks {
			require.Equal(t, ids[i], chunk.ChunkID)
			require.Equal(t, i < 199, chunk.IsDeleted)
		}
	})
	t.Run("incomplete_message", func(t *testing.T) {
		response := requestEvalContext(t, db, evalContextTestToken, auth, "1.0", EvalContextBatchRequest{AssistantMessageID: "a-pending"})
		requireEvalContextError(t, response, http.StatusConflict, "MESSAGE_INCOMPLETE")
	})
	t.Run("completed_message_without_statistics_table", func(t *testing.T) {
		response := requestEvalContext(t, db, evalContextTestToken, auth, "1.0", EvalContextBatchRequest{
			AssistantMessageID: "a-1",
			ChunkIDs:           []string{"c-2", "missing-first", "c-1", "missing-second", "c-2"},
		})
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, "1.0", response.Header().Get("X-Eval-Contract-Version"))
		require.JSONEq(t, `{
			"contract_version":"1.0", "message_status":"completed", "tenant_id":"10042",
			"session_id":"sess-1", "request_id":"req-1", "user_message_id":"u-1", "assistant_message_id":"a-1",
			"qa_mode":"agent", "channel":"feishu", "model_id":"model-1", "agent_id":"agent-kb", "is_fallback":false,
			"query":"What are the lodging limits?", "final_answer":"Tier one: 650, tier two: 450.",
			"knowledge_references":[
				{"document_number":1,"fragment_number":1,"knowledge_id":"doc-1","knowledge_base_id":"kb-1","chunk_id":"c-1","title":"Travel policy"},
				{"document_number":1,"fragment_number":2,"knowledge_id":"doc-1","knowledge_base_id":"kb-1","chunk_id":"c-2","title":"Travel policy"}
			],
			"tool_calls_summary":{"total_calls":3,"failed_calls":1,"tool_names":["knowledge_search","wiki_read_page"]},
			"chunks":[
				{"chunk_id":"c-2","knowledge_id":"doc-1","knowledge_base_id":"kb-1","knowledge_title":"Travel policy","chunk_type":"text","chunk_index":2,"content":"Tier two: 450.","context_header":"# Lodging","rendered_text":"# Lodging\n\nTier two: 450.","content_revision":2,"is_enabled":true,"is_deleted":false},
				{"chunk_id":"c-1","knowledge_id":"doc-1","knowledge_base_id":"kb-1","knowledge_title":"Travel policy","chunk_type":"text","chunk_index":1,"content":"Tier one: 650.","context_header":"# Lodging","rendered_text":"# Lodging\n\nTier one: 650.","content_revision":1,"is_enabled":true,"is_deleted":true},
				{"chunk_id":"c-2","knowledge_id":"doc-1","knowledge_base_id":"kb-1","knowledge_title":"Travel policy","chunk_type":"text","chunk_index":2,"content":"Tier two: 450.","context_header":"# Lodging","rendered_text":"# Lodging\n\nTier two: 450.","content_revision":2,"is_enabled":true,"is_deleted":false}
			],
			"missing_chunk_ids":["missing-first","missing-second"]
		}`, response.Body.String())
	})

	// Use a fresh connection pool when testing optional agent_statistics_turns table
	// because evalCatalogHasTable memoizes table presence per pool.
	dbWithStats := setupEvalContextTestDB(t)
	setupEvalFeedbackTable(t, dbWithStats)
	require.NoError(t, dbWithStats.Exec(`INSERT INTO sessions (id, tenant_id) VALUES ('sess-1', 10042)`).Error)
	require.NoError(t, dbWithStats.Exec(`INSERT INTO messages
		(id, session_id, request_id, content, role, knowledge_references, agent_steps, is_completed, is_fallback, channel, agent_id, model_id, created_at)
		VALUES
		('u-1', 'sess-1', 'req-1', 'What are the lodging limits?', 'user', '[]', '[]', 1, 0, 'feishu', '', '', ?),
		('a-1', 'sess-1', 'req-1', 'Tier one: 650, tier two: 450.', 'assistant', '[]', '[]', 1, 0, 'feishu', 'agent-kb', 'model-1', ?)`,
		now, now.Add(time.Second)).Error)

	insertEvalFeedbackTurn(t, dbWithStats, "a-1", 0, now, `{}`, nil)
	insertEvalFeedbackTurn(t, dbWithStats, "a-different", 1, now, `{}`, map[string]evalStoredVote{
		"voter": {Vote: -1, EventAt: now, Reason: "Feedback for another answer"},
	})
	request := EvalContextBatchRequest{AssistantMessageID: "a-1"}
	t.Run("no_feedback", func(t *testing.T) {
		response := requestEvalContext(t, dbWithStats, evalContextTestToken, auth, "1.0", request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		require.Equal(t, `"a-1"`, string(body["assistant_message_id"]))
		require.NotContains(t, body, "answer_feedback")
	})
	t.Run("answer_feedback", func(t *testing.T) {
		votes, err := json.Marshal(map[string]evalStoredVote{
			"supporter": {Vote: 1, EventAt: now},
			"reviewer":  {Vote: -1, EventAt: now.Add(time.Second), Reason: "Incorrect lodging limit"},
		})
		require.NoError(t, err)
		require.NoError(t, dbWithStats.Exec(`UPDATE agent_statistics_turns SET feedback_version = 2, feedback = ?, updated_at = ? WHERE turn_id = 'a-1'`,
			string(votes), now.Add(2*time.Second)).Error)
		response := requestEvalContext(t, dbWithStats, evalContextTestToken, auth, "1.0", request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		require.JSONEq(t, `{
			"likes":1, "dislikes":1, "latest_vote":-1, "latest_reason":"Incorrect lodging limit",
			"feedback_version":2, "updated_at":"2026-01-01T00:00:02Z"
		}`, string(body["answer_feedback"]))
	})
}

func TestEvalContextHandler_FeedbackEventsSecurityAndContract(t *testing.T) {
	db := setupEvalContextTestDB(t)
	auth := "Bearer " + evalContextTestToken
	for _, tc := range []struct {
		name, token, auth, version, query string
		status                            int
		code                              string
	}{
		{"short_token", strings.Repeat("x", 31), auth, "", "", http.StatusNotFound, ""},
		{"missing_bearer", evalContextTestToken, "", "", "", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"wrong_bearer", evalContextTestToken, "Bearer " + strings.Repeat("x", len(evalContextTestToken)), "", "", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"unsupported_version", evalContextTestToken, auth, "2.0", "", http.StatusBadRequest, "UNSUPPORTED_CONTRACT_VERSION"},
		{"oversized_limit", evalContextTestToken, auth, "1.0", "?limit=201", http.StatusBadRequest, "INVALID_BATCH_SIZE"},
		{"invalid_since", evalContextTestToken, auth, "1.0", "?since=2026-01-01", http.StatusBadRequest, "INVALID_SINCE_TIMESTAMP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := requestEvalFeedbackEvents(t, db, tc.token, tc.auth, tc.version, tc.query)
			requireEvalContextError(t, response, tc.status, tc.code)
		})
	}
	t.Run("compatible_version_and_missing_statistics_table", func(t *testing.T) {
		token := strings.Repeat("x", 32)
		response := requestEvalFeedbackEvents(t, db, token, "Bearer "+token, "1.1", "?limit=200")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, "1.0", response.Header().Get("X-Eval-Contract-Version"))
		require.JSONEq(t, `{"contract_version":"1.0","items":[]}`, response.Body.String())
	})
}

func TestEvalContextHandler_FeedbackEvents(t *testing.T) {
	db := setupEvalContextTestDB(t)
	setupEvalFeedbackTable(t, db)
	since := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	tied := since.Add(time.Second)
	liked := map[string]evalStoredVote{"voter": {Vote: 1, EventAt: since}}
	fallbackContext := `{"langfuse_traceparent":"00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-0123456789abcdef-01"}`
	for _, id := range []string{"a-start", "b-fallback", "c-fallback"} {
		require.NoError(t, db.Exec(`INSERT INTO messages (id, execution_context) VALUES (?, ?)`, id, fallbackContext).Error)
	}

	insertEvalFeedbackTurn(t, db, "e-mixed", 3, since.Add(3*time.Second), `{}`, map[string]evalStoredVote{
		"supporter": {Vote: 1, EventAt: since},
		"reviewer":  {Vote: -1, EventAt: tied, Reason: "Missing source"},
		"canceled":  {Vote: 0, EventAt: tied, EventID: "later-at-same-time"},
	})
	insertEvalFeedbackTurn(t, db, "d-canceled", 2, since.Add(2*time.Second), `{}`, map[string]evalStoredVote{
		"voter": {Vote: 0, EventAt: tied},
	})
	insertEvalFeedbackTurn(t, db, "c-fallback", 1, tied,
		`{"langfuse_traceparent":"00-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz-0123456789abcdef-01"}`, liked)
	insertEvalFeedbackTurn(t, db, "a-start", 4, since,
		`{"channel":"feishu","langfuse_traceparent":"00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"}`,
		map[string]evalStoredVote{
			"supporter": {Vote: 1, EventAt: since.Add(-4 * time.Second)},
			"older":     {Vote: -1, Reason: "Older reason", EventAt: since.Add(-3 * time.Second)},
			"newer":     {Vote: -1, Reason: " Newest nonempty reason ", EventAt: since.Add(-2 * time.Second)},
			"blank":     {Vote: -1, Reason: " ", EventAt: since.Add(-time.Second)},
		})
	insertEvalFeedbackTurn(t, db, "b-fallback", 1, tied, `{}`, liked)
	insertEvalFeedbackTurn(t, db, "zero-version", 0, since, `{}`, liked)
	insertEvalFeedbackTurn(t, db, "before-since", 1, since.Add(-time.Second), `{}`, liked)

	auth := "Bearer " + evalContextTestToken
	query := "?since=" + since.Format(time.RFC3339)
	const firstEvent = `{
		"assistant_message_id":"a-start", "user_message_id":"u-1", "session_id":"sess-1", "tenant_id":"10042",
		"trace_id":"0123456789abcdef0123456789abcdef", "channel":"feishu",
		"likes":1, "dislikes":3, "latest_vote":-1, "reason":"Newest nonempty reason",
		"feedback_version":4, "updated_at":"2026-01-01T00:00:00Z"
	}`
	t.Run("incremental_order_and_traceparent_fallback", func(t *testing.T) {
		response := requestEvalFeedbackEvents(t, db, evalContextTestToken, auth, "1.0", query+"&limit=50")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, "1.0", response.Header().Get("X-Eval-Contract-Version"))
		require.JSONEq(t, `{"contract_version":"1.0","items":[`+firstEvent+`,{
			"assistant_message_id":"b-fallback", "user_message_id":"u-1", "session_id":"sess-1", "tenant_id":"10042",
			"trace_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "channel":"web",
			"likes":1, "dislikes":0, "latest_vote":1, "feedback_version":1, "updated_at":"2026-01-01T00:00:01Z"
		},{
			"assistant_message_id":"c-fallback", "user_message_id":"u-1", "session_id":"sess-1", "tenant_id":"10042",
			"trace_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "channel":"web",
			"likes":1, "dislikes":0, "latest_vote":1, "feedback_version":1, "updated_at":"2026-01-01T00:00:01Z"
		},{
			"assistant_message_id":"d-canceled", "user_message_id":"u-1", "session_id":"sess-1", "tenant_id":"10042",
			"channel":"web", "likes":0, "dislikes":0, "latest_vote":0,
			"feedback_version":2, "updated_at":"2026-01-01T00:00:02Z"
		},{
			"assistant_message_id":"e-mixed", "user_message_id":"u-1", "session_id":"sess-1", "tenant_id":"10042",
			"channel":"web", "likes":1, "dislikes":1, "latest_vote":0, "reason":"Missing source",
			"feedback_version":3, "updated_at":"2026-01-01T00:00:03Z"
		}]}`, response.Body.String())
	})
	t.Run("limit_applies_to_ordered_results", func(t *testing.T) {
		response := requestEvalFeedbackEvents(t, db, evalContextTestToken, auth, "1.0", query+"&limit=1")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.JSONEq(t, `{"contract_version":"1.0","items":[`+firstEvent+`]}`, response.Body.String())
	})
}

func TestEvalSuccessfulRequestsAreReadOnlyAndUntraced(t *testing.T) {
	mgr, capture := langfusetest.Start(t)
	db := openCatalogDB(t)
	setupEvalSampleTables(t, db, false)
	seedEvalSampleData(t, db, false)
	setupEvalFeedbackTable(t, db)
	execAll(t, db, "PRAGMA query_only = ON")
	h := NewEvalContextHandler(db, evalContextTestToken)
	for _, tc := range []struct {
		method, path, body string
		handle             gin.HandlerFunc
	}{
		{http.MethodPost, "context-batch", `{"probe":true}`, h.GetContextBatch},
		{http.MethodGet, "feedback-events", "", h.GetFeedbackEvents},
		{http.MethodPost, "kb-sample-units", `{"tenant_id":"1","kb_ids":["kb-doc"]}`, h.GetKBSampleUnits},
		{http.MethodGet, "catalog", "", h.GetCatalog},
		{http.MethodPost, "prompts/invalidate", `{"prompt_names":["fixture/read-only"]}`, h.InvalidatePrompts},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := gin.New()
			path := "/api/v1/internal/eval/" + tc.path
			r.Handle(tc.method, path, tc.handle)
			req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+evalContextTestToken)
			req.Header.Set("X-Eval-Contract-Version", "1.0")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, "1.0", w.Header().Get("X-Eval-Contract-Version"))
			var body struct {
				Version string `json:"contract_version"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "1.0", body.Version)
			require.NoError(t, mgr.ForceFlush(t.Context()))
			require.Empty(t, capture.Spans())
		})
	}
}
