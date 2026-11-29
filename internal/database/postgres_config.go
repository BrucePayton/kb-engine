package database

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
)

// PostgresDSN uses the same authentication and TLS settings for runtime and migrations.
func PostgresDSN(migration bool) (string, error) {
	mode := os.Getenv("DB_SSLMODE")
	if mode == "" {
		mode = "disable"
	}
	switch mode {
	case "disable", "require", "verify-ca", "verify-full":
	default:
		return "", fmt.Errorf("DB_SSLMODE must be disable, require, verify-ca, or verify-full")
	}
	root := os.Getenv("DB_SSLROOTCERT")
	if root != "" && mode == "disable" {
		return "", fmt.Errorf("DB_SSLROOTCERT requires TLS")
	}
	host, port := os.Getenv("DB_HOST"), os.Getenv("DB_PORT")
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "5432"
	}
	dbName := os.Getenv("DB_NAME")
	dsn := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD")),
		Host:   net.JoinHostPort(host, port), Path: "/" + dbName, RawPath: "/" + url.PathEscape(dbName),
	}
	params := url.Values{"sslmode": {mode}}
	if root != "" {
		params.Set("sslrootcert", root)
	}
	if migration {
		drivers := strings.Split(os.Getenv("RETRIEVE_DRIVER"), ",")
		skipEmbedding := !slices.Contains(drivers, "postgres")
		params.Set("options", fmt.Sprintf("-c app.skip_embedding=%t", skipEmbedding))
	} else {
		params.Set("TimeZone", "UTC")
	}
	dsn.RawQuery = params.Encode()
	return dsn.String(), nil
}
