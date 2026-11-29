package database

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestIntegratedPostgresDSN(t *testing.T) {
	t.Setenv("DB_HOST", "2001:db8::5")
	t.Setenv("DB_PORT", "5433")
	t.Setenv("DB_USER", "app user")
	t.Setenv("DB_PASSWORD", "p+?@/#")
	t.Setenv("DB_NAME", "deployment database")
	t.Setenv("DB_SSLMODE", "verify-full")
	t.Setenv("DB_SSLROOTCERT", "/run/ca bundle/root.pem")
	t.Setenv("RETRIEVE_DRIVER", "qdrant,postgres")

	for _, migration := range []bool{false, true} {
		dsn, err := PostgresDSN(migration)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		password, _ := parsed.User.Password()
		if parsed.Hostname() != "2001:db8::5" || parsed.Port() != "5433" ||
			parsed.User.Username() != "app user" || password != "p+?@/#" ||
			parsed.Path != "/deployment database" {
			t.Fatal("DSN did not round-trip credentials and server identity")
		}
		query := parsed.Query()
		if query.Get("sslmode") != "verify-full" || query.Get("sslrootcert") != "/run/ca bundle/root.pem" {
			t.Fatal("DSN did not preserve TLS verification")
		}
		if migration && query.Get("options") != "-c app.skip_embedding=false" {
			t.Fatal("migration did not have the configured embeddings setting")
		}
	}

	t.Setenv("DB_SSLMODE", "disable")
	if _, err := PostgresDSN(false); err == nil {
		t.Fatal("disabled TLS accepted an explicit root certificate")
	}
	t.Setenv("DB_SSLROOTCERT", "")
	t.Setenv("DB_SSLMODE", "")
	dsn, err := PostgresDSN(false)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Query().Get("sslmode") != "disable" {
		t.Fatal("standalone default changed")
	}
}

func TestRequireCurrentSchemaOnlyReadsExistingHistory(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"000001_base.up.sql", "000017_update.up.sql", "000018_skip.down.sql"} {
		if err := os.WriteFile(filepath.Join(directory, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := RequireCurrentSchema(ctx, db, directory); err == nil {
		t.Fatal("absent migration history passed")
	}
	if _, err := db.Exec("CREATE TABLE schema_migrations (version INT, dirty BOOL)"); err != nil {
		t.Fatalf("validation touched schema history: %v", err)
	}
	if _, err := db.Exec("INSERT INTO schema_migrations VALUES (16, false)"); err != nil {
		t.Fatal(err)
	}
	if err := RequireCurrentSchema(ctx, db, directory); err == nil {
		t.Fatal("older schema passed")
	}
	if _, err := db.Exec("UPDATE schema_migrations SET version = 17, dirty = true"); err != nil {
		t.Fatal(err)
	}
	if err := RequireCurrentSchema(ctx, db, directory); err == nil {
		t.Fatal("dirty schema passed")
	}
	if _, err := db.Exec("UPDATE schema_migrations SET dirty = false"); err != nil {
		t.Fatal(err)
	}
	if err := RequireCurrentSchema(ctx, db, directory); err != nil {
		t.Fatal(err)
	}
}
