package handler

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestEvalCatalogMetadataProbeCacheHitsAndIsolatesPools(t *testing.T) {
	withTable := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, withTable)
	withoutTable := openCatalogDB(t)

	require.True(t, evalCatalogHasTable(withTable, "knowledges"))
	require.False(t, evalCatalogHasTable(withoutTable, "knowledges"))

	require.NoError(t, withTable.Exec("DROP TABLE knowledges").Error)
	require.True(t, evalCatalogHasTable(withTable, "knowledges"),
		"cached positive table probe must not consult the database again")
	require.NoError(t, withTable.Transaction(func(tx *gorm.DB) error {
		require.True(t, evalCatalogHasTable(tx.Session(&gorm.Session{NewDB: true}), "knowledges"))
		return nil
	}))

	execAll(t, withoutTable, `CREATE TABLE knowledges (id TEXT PRIMARY KEY)`)
	require.False(t, evalCatalogHasTable(withoutTable, "knowledges"),
		"cached negative table probe must not consult the database again")

	otherPool := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, otherPool)
	require.True(t, evalCatalogHasTable(otherPool, "knowledges"))
}

func TestEvalCatalogMetadataProbeColumnCacheHitsAndIsolatesPools(t *testing.T) {
	withColumn := openCatalogDB(t)
	execAll(t, withColumn, `CREATE TABLE wiki_pages (
		id TEXT PRIMARY KEY, integration_batch_id TEXT NOT NULL DEFAULT '')`)
	require.True(t, evalCatalogHasColumn(withColumn, "wiki_pages", "integration_batch_id"))
	require.True(t, evalCatalogHasColumn(withColumn, "wiki_pages", "id"))

	require.NoError(t, withColumn.Exec("DROP TABLE wiki_pages").Error)
	require.True(t, evalCatalogHasColumn(withColumn, "wiki_pages", "integration_batch_id"),
		"cached positive column probe must not consult the database again")

	withoutColumn := openCatalogDB(t)
	execAll(t, withoutColumn, `CREATE TABLE wiki_pages (id TEXT PRIMARY KEY)`)
	require.False(t, evalCatalogHasColumn(withoutColumn, "wiki_pages", "integration_batch_id"))
	require.True(t, evalCatalogHasColumn(withoutColumn, "wiki_pages", "id"))

	execAll(t, withoutColumn, `ALTER TABLE wiki_pages ADD COLUMN integration_batch_id TEXT NOT NULL DEFAULT ''`)
	require.False(t, evalCatalogHasColumn(withoutColumn, "wiki_pages", "integration_batch_id"),
		"cached negative column probe must not consult the database again")
}
