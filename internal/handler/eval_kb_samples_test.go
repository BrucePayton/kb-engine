package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const evalSampleUnitsTestPath = "/api/v1/internal/eval/kb-sample-units"

func setupEvalSampleTables(t *testing.T, db *gorm.DB, withWiki bool) {
	t.Helper()
	setupEvalCatalogCoreTables(t, db)
	execAll(t, db,
		`DROP TABLE IF EXISTS knowledges;`,
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			title TEXT, file_name TEXT, parse_status TEXT, integration_batch_id TEXT NOT NULL DEFAULT '',
			deleted_at DATETIME);`,
		`CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_id TEXT, knowledge_base_id TEXT,
			chunk_type TEXT, chunk_index INTEGER, context_header TEXT, content TEXT, is_enabled BOOLEAN NOT NULL DEFAULT 1,
			integration_batch_id TEXT NOT NULL DEFAULT '', deleted_at DATETIME);`,
	)
	if withWiki {
		execAll(t, db,
			`CREATE TABLE wiki_pages (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
				integration_batch_id TEXT NOT NULL DEFAULT '', slug TEXT, title TEXT, page_type TEXT,
				status TEXT, summary TEXT, content TEXT, source_refs TEXT, in_links TEXT, deleted_at DATETIME);`,
		)
	}
}

func seedEvalSampleData(t *testing.T, db *gorm.DB, withWiki bool) {
	t.Helper()
	execAll(t, db,
		`INSERT INTO tenants VALUES (1, 'Alpha', 'alpha space', 'active', '`+catalogSecretCredential+`', '`+catalogSecretStorage+`', '`+catalogSecretParser+`', '`+catalogSecretPrincipal+`', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO tenants VALUES (2, 'Beta', 'beta space', 'active', NULL, NULL, NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-doc', 1, '差旅报销规范库', '', 'document', 0, '', 'emb-1', 'sum-1', '{}', NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-faq', 1, '员工常见问答库', '', 'faq', 0, '', 'emb-1', 'sum-1', '{}', NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-temp', 1, '临时库', '', 'document', 1, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-beta', 2, 'Beta 空间库', '', 'document', 0, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledges VALUES ('doc-1', 1, 'kb-doc', '差旅住宿办法', 'travel.md', 'completed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('doc-del', 1, 'kb-doc', '已删除制度', 'old.md', 'completed', '', '2026-12-05');`,
		`INSERT INTO knowledges VALUES ('doc-faq', 1, 'kb-faq', '报销FAQ', 'faq.md', 'completed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('doc-beta', 2, 'kb-beta', 'Beta制度', 'beta.md', 'completed', '', NULL);`,
		`INSERT INTO chunks VALUES ('c-text-1', 1, 'doc-1', 'kb-doc', 'text', 0, '# 第一章 总则', '一线城市北上广深普通员工住宿报销上限为 650 元/晚（含税）。', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-text-2', 1, 'doc-1', 'kb-doc', 'text', 1, '# 第二章 审批', '单次出差累计报销总额超过 2000 元须由一级部门总监线上加签。', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-table-1', 1, 'doc-1', 'kb-doc', 'text', 2, '# 附表 职级标准', '| 职级 | 一线城市上限 | 二线城市上限 |`+"\n"+`| --- | --- | --- |`+"\n"+`| 普通员工 | 650元 | 450元 |', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-table-2', 1, 'doc-1', 'kb-doc', 'table_summary', 3, '', '交通工具标准表：普通员工城际高铁限二等座，单程飞行超 4 小时可申请经济舱。', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-faq-1', 1, 'doc-faq', 'kb-faq', 'faq', 0, '', '问：发票遗失如何报销？答：须提供订单支付截图并由财务主管核验签批。', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-disabled', 1, 'doc-1', 'kb-doc', 'text', 4, '', '已停用条款不应被抽样', 0, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-deleted', 1, 'doc-1', 'kb-doc', 'text', 5, '', '软删分块不应被抽样', 1, '', '2026-12-04');`,
		`INSERT INTO chunks VALUES ('c-del-doc', 1, 'doc-del', 'kb-doc', 'text', 0, '', '父文档软删不应被抽样', 1, '', NULL);`,
		`INSERT INTO chunks VALUES ('c-batch', 1, 'doc-1', 'kb-doc', 'text', 6, '', '集成影子批次不应被抽样', 1, 'batch-9', NULL);`,
		`INSERT INTO chunks VALUES ('c-beta', 2, 'doc-beta', 'kb-beta', 'text', 0, '', '跨租户文本绝不可泄漏', 1, '', NULL);`,
	)
	if !withWiki {
		return
	}
	execAll(t, db,
		`INSERT INTO wiki_pages VALUES ('w-index', 1, 'kb-doc', '', 'index', '目录索引', 'index', 'published', '', '目录不作为问答样本', '[]', '[]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('w-pub-1', 1, 'kb-doc', '', 'policy/hotel', '一线城市住宿规则', 'concept', 'published', '住宿摘要', '北上广深总监级住宿标准为 900 元/晚，普通员工为 650 元/晚。', '["doc-1|差旅住宿办法"]', '["index"]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('w-draft', 1, 'kb-doc', '', 'policy/draft', '未发布草稿', 'concept', 'draft', '', '草稿不应被抽样', '["doc-1"]', '[]', NULL);`,
	)
}

func requestEvalSampleUnits(
	t *testing.T,
	db *gorm.DB,
	token, authorization, contractHeader string,
	body any,
) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	if h := NewEvalContextHandlerFromEnv(db); h.Enabled() {
		router.POST(evalSampleUnitsTestPath, h.GetKBSampleUnits)
	}
	var raw []byte
	switch v := body.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(http.MethodPost, evalSampleUnitsTestPath, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if contractHeader != "" {
		req.Header.Set("X-Eval-Contract-Version", contractHeader)
	}
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	return resp
}

func TestEvalKBSampleUnits_AuthAndValidation(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalSampleTables(t, db, true)
	seedEvalSampleData(t, db, true)
	bearer := "Bearer " + evalContextTestToken
	validReq := EvalKBSampleUnitsRequest{TenantID: "1", KBIDs: []string{"kb-doc"}}

	require.Equal(t, http.StatusNotFound, requestEvalSampleUnits(t, db, "", bearer, "", validReq).Code)
	require.Equal(t, http.StatusNotFound, requestEvalSampleUnits(t, db, "short", "Bearer short", "", validReq).Code)
	require.Equal(t, http.StatusUnauthorized, requestEvalSampleUnits(t, db, evalContextTestToken, "Bearer wrong", "", validReq).Code)
	require.Equal(t, http.StatusBadRequest, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "2.0", validReq).Code)
	require.Equal(t, http.StatusBadRequest, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0", "{invalid").Code)
	require.Equal(t, http.StatusBadRequest, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0",
		EvalKBSampleUnitsRequest{TenantID: "abc", KBIDs: []string{"kb-doc"}}).Code)
	require.Equal(t, http.StatusBadRequest, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0",
		EvalKBSampleUnitsRequest{TenantID: "1", KBIDs: nil}).Code)
	require.Equal(t, http.StatusBadRequest, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0",
		EvalKBSampleUnitsRequest{TenantID: "1", KBIDs: []string{"kb-doc"}, MaxTotalUnits: 61}).Code)
	require.Equal(t, http.StatusNotFound, requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0",
		EvalKBSampleUnitsRequest{TenantID: "999", KBIDs: []string{"kb-doc"}}).Code)
	cross := requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0",
		EvalKBSampleUnitsRequest{TenantID: "1", KBIDs: []string{"kb-beta", "kb-temp"}})
	require.Equal(t, http.StatusNotFound, cross.Code)
	require.NotContains(t, cross.Body.String(), "跨租户")
}

func TestEvalKBSampleUnits_StratifiedDeterministicAndNeverReadsSecrets(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalSampleTables(t, db, true)
	seedEvalSampleData(t, db, true)

	sqlDB, err := db.DB()
	require.NoError(t, err)
	conn, err := sqlDB.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, column, _ string) int {
			if op == sqlite3.SQLITE_READ {
				switch table + "." + column {
				case "tenants.credentials", "tenants.storage_engine_config",
					"tenants.parser_engine_config", "tenants.api_principal_config":
					return sqlite3.SQLITE_DENY
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	require.NoError(t, conn.Close())

	req := EvalKBSampleUnitsRequest{
		TenantID:        "1",
		KBIDs:           []string{"kb-doc", "kb-faq", "kb-beta"},
		PerStratumLimit: 5,
		MaxTotalUnits:   20,
		Seed:            "v2-4-deterministic-seed",
	}
	bearer := "Bearer " + evalContextTestToken
	resp1 := requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0", req)
	require.Equal(t, http.StatusOK, resp1.Code, resp1.Body.String())
	resp2 := requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0", req)
	require.Equal(t, resp1.Body.String(), resp2.Body.String(), "identical seed must return identical unit ordering")

	var out EvalKBSampleUnitsResponse
	require.NoError(t, json.Unmarshal(resp1.Body.Bytes(), &out))
	require.Equal(t, "1.0", out.ContractVersion)
	require.Equal(t, "1", out.TenantID)
	require.Equal(t, []string{"kb-doc", "kb-faq"}, out.KBIDs)
	require.Equal(t, map[string]int{
		"doc_text":  2,
		"table":     2,
		"faq":       1,
		"wiki_page": 1,
	}, out.StratumCounts)
	require.Len(t, out.Units, 6)

	for _, u := range out.Units {
		require.NotContains(t, u.Content, "不应被抽样")
		require.NotContains(t, u.Content, "跨租户")
		if u.Stratum == "wiki_page" {
			require.Equal(t, "wiki:w-pub-1", u.UnitID)
			require.Equal(t, []string{"doc-1"}, u.SourceKnowledgeIDs)
		}
	}
}

func TestEvalKBSampleUnits_PureKBEngineSchemaWithoutIntegrationColumns(t *testing.T) {
	db := openCatalogDB(t)
	execAll(t, db,
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, deleted_at DATETIME);`,
		`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, name TEXT, type TEXT,
			is_temporary BOOLEAN NOT NULL DEFAULT 0, deleted_at DATETIME);`,
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			title TEXT, file_name TEXT, parse_status TEXT, deleted_at DATETIME);`,
		`CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_id TEXT, knowledge_base_id TEXT,
			chunk_type TEXT, chunk_index INTEGER, context_header TEXT, content TEXT, is_enabled BOOLEAN NOT NULL DEFAULT 1,
			deleted_at DATETIME);`,
		`CREATE TABLE wiki_pages (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			slug TEXT, title TEXT, page_type TEXT, status TEXT, summary TEXT, content TEXT, source_refs TEXT, deleted_at DATETIME);`,
		`INSERT INTO tenants VALUES (1, 'PureKBEngine', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-pure', 1, '标准库', 'document', 0, NULL);`,
		`INSERT INTO knowledges VALUES ('doc-pure', 1, 'kb-pure', '标准文档', 'std.md', 'completed', NULL);`,
		`INSERT INTO chunks VALUES ('c-pure', 1, 'doc-pure', 'kb-pure', 'text', 0, '# 规则', '纯 kb-engine 表结构下稳定抽样不依赖 integration 列。', 1, NULL);`,
		`INSERT INTO wiki_pages VALUES ('w-pure', 1, 'kb-pure', 'rules/pure', '规则总览', 'concept', 'published', '摘要', '纯 kb-engine 表结构下的已发布 Wiki 页内容充足。', '["doc-pure|标准文档"]', NULL);`,
	)
	resp := requestEvalSampleUnits(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "1.0", EvalKBSampleUnitsRequest{
		TenantID: "1", KBIDs: []string{"kb-pure"},
	})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out EvalKBSampleUnitsResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	require.Equal(t, 1, out.StratumCounts["doc_text"])
	require.Equal(t, 1, out.StratumCounts["wiki_page"])
	require.Len(t, out.Units, 2)
}

func TestEvalKBSampleUnits_DegradesWithoutWikiTableAndHonorsTimeout(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalSampleTables(t, db, false)
	seedEvalSampleData(t, db, false)
	bearer := "Bearer " + evalContextTestToken
	req := EvalKBSampleUnitsRequest{TenantID: "1", KBIDs: []string{"kb-doc"}, MaxTotalUnits: 2}

	resp := requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0", req)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out EvalKBSampleUnitsResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	require.Len(t, out.Units, 2)
	require.Zero(t, out.StratumCounts["wiki_page"])

	pool, err := db.DB()
	require.NoError(t, err)
	held, err := pool.Conn(t.Context())
	require.NoError(t, err)
	defer held.Close()
	start := time.Now()
	timedOut := requestEvalSampleUnits(t, db, evalContextTestToken, bearer, "1.0", req)
	require.Equal(t, http.StatusInternalServerError, timedOut.Code)
	require.Contains(t, strings.ToUpper(timedOut.Body.String()), "DB_TIMEOUT")
	require.InDelta(t, 3, time.Since(start).Seconds(), 1.2)
}
