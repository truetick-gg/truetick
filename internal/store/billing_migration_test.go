package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration0002Billing(t *testing.T) {
	dsn := testDSN(t)
	ctx := context.Background()
	if err := RunMigrations(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var bal int64
	if err := conn.QueryRow(ctx, "SELECT balance_micros FROM wallets WHERE account_id='default'").Scan(&bal); err != nil {
		t.Fatalf("default wallet missing: %v", err)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM ledger").Scan(&n); err != nil {
		t.Fatalf("ledger table missing: %v", err)
	}
	// servers.account_id / ram_mb exist:
	if _, err := conn.Exec(ctx, "SELECT account_id, ram_mb FROM servers LIMIT 1"); err != nil {
		t.Fatalf("servers billing columns missing: %v", err)
	}
}
