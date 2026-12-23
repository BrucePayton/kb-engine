package handler

import (
	"bytes"
	"fmt"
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

func denyEvalBusinessTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	conn, err := sqlDB.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, _, _ string) int {
			switch op {
			case sqlite3.SQLITE_READ, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_INSERT, sqlite3.SQLITE_DELETE:
				switch table {
				case "messages", "chunks", "knowledges", "sessions", "wiki_pages", "agent_statistics_turns":
					return sqlite3.SQLITE_DENY
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	require.NoError(t, conn.Close())
}

func requestEvalContextRaw(
	t *testing.T, db *gorm.DB, token, authorization string, headers map[string]string, body []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	router.POST(evalContextTestPath, NewEvalContextHandlerFromEnv(db).GetContextBatch)
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(http.MethodPost, evalContextTestPath, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	return response
}

func requireStrictProbeOK(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, evalContractVersion, response.Header().Get("X-Eval-Contract-Version"))
	require.JSONEq(t, `{"contract_version":"1.0","probe":"ok"}`, response.Body.String())
}

func TestEvalContextHandler_StrictProbeHeaderSkipsBusinessTables(t *testing.T) {
	db := setupEvalContextTestDB(t)
	denyEvalBusinessTables(t, db)
	auth := "Bearer " + evalContextTestToken

	body := []byte(`{"probe":false,"assistant_message_id":"missing-message","chunk_ids":["missing-chunk"]}`)
	requireStrictProbeOK(t, requestEvalContextRaw(t, db, evalContextTestToken, auth,
		map[string]string{"X-Eval-Probe": "1"}, body))

	requireStrictProbeOK(t, requestEvalContextRaw(t, db, evalContextTestToken, auth,
		map[string]string{"X-Eval-Probe": "1"}, nil))

	requireStrictProbeOK(t, requestEvalContextRaw(t, db, evalContextTestToken, auth,
		map[string]string{"X-Eval-Probe": "true"}, nil))

	requireStrictProbeOK(t, requestEvalContextRaw(t, db, evalContextTestToken, auth, nil,
		[]byte(`{"probe":true}`)))
}

func TestEvalContextHandler_StrictProbeHeaderTakesPrecedenceOverBody(t *testing.T) {
	db := setupEvalContextTestDB(t)
	auth := "Bearer " + evalContextTestToken
	response := requestEvalContextRaw(t, db, evalContextTestToken, auth,
		map[string]string{"X-Eval-Probe": "1"},
		[]byte(`{"assistant_message_id":"missing-message"}`))
	requireStrictProbeOK(t, response)
}

func TestEvalContextHandler_StrictProbeHeaderKeepsAuthAndContractGuards(t *testing.T) {
	db := setupEvalContextTestDB(t)
	validAuth := "Bearer " + evalContextTestToken

	requireEvalContextError(t, requestEvalContextRaw(t, db, evalContextTestToken, "",
		map[string]string{"X-Eval-Probe": "1"}, nil), http.StatusUnauthorized, "UNAUTHORIZED")
	requireEvalContextError(t, requestEvalContextRaw(t, db, evalContextTestToken, validAuth,
		map[string]string{"X-Eval-Probe": "1", "X-Eval-Contract-Version": "2.0"}, nil),
		http.StatusBadRequest, "UNSUPPORTED_CONTRACT_VERSION")
	requireEvalContextError(t, requestEvalContextRaw(t, db, "", validAuth,
		map[string]string{"X-Eval-Probe": "1"}, nil), http.StatusNotFound, "")
}

func TestEvalContextHandler_StrictProbeDBFailureReturns503(t *testing.T) {
	db := setupEvalContextTestDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	response := requestEvalContextRaw(t, db, evalContextTestToken, "Bearer "+evalContextTestToken,
		map[string]string{"X-Eval-Probe": "1"}, nil)
	requireEvalContextError(t, response, http.StatusServiceUnavailable, "INTERNAL_DB_ERROR")
	require.False(t, strings.Contains(response.Body.String(), "probe"))
}

func TestEvalContextHandler_StrictProbeProtocolConstants(t *testing.T) {
	require.Contains(t, evalStrictProbeSQL, "SET LOCAL statement_timeout")
	require.Contains(t, evalStrictProbeSQL, "1500ms")
	require.Less(t, evalStrictProbeSQLTimeout(), evalReadTimeout)
}

func evalStrictProbeSQLTimeout() time.Duration {
	var ms int
	_, err := fmt.Sscanf(evalStrictProbeSQL, "SET LOCAL statement_timeout = '%dms'", &ms)
	if err != nil {
		return time.Duration(-1)
	}
	return time.Duration(ms) * time.Millisecond
}
