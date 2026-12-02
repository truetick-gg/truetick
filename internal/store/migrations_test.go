package store

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// testDSN returns the test DB DSN or skips the test.
func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run store integration tests (see docker-compose.yml)")
	}
	return dsn
}

func TestRunMigrationsCreatesServers(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM servers").Scan(&n); err != nil {
		t.Fatalf("servers table not usable: %v", err)
	}
}
