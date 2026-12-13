// Package pgtest gives Postgres tests a schema of their own. Tests skip
// unless STEWARD_TEST_DATABASE_URL is set (make test-pg sets it).
package pgtest

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the pgx driver

	"github.com/oklog/ulid/v2"
)

// URLEnv names the variable with the test database URL.
const URLEnv = "STEWARD_TEST_DATABASE_URL"

// Schema creates an empty schema for one test, dropped at the end, and
// returns a URL whose connections use it.
func Schema(t testing.TB) string {
	t.Helper()
	base := os.Getenv(URLEnv)
	if base == "" {
		t.Skip(URLEnv + " is not set; run make test-pg")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	name := "st_" + strings.ToLower(ulid.Make().String())
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+name); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		admin.ExecContext(context.Background(), `DROP SCHEMA `+name+` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("%s must be a postgres:// URL: %v", URLEnv, err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}
