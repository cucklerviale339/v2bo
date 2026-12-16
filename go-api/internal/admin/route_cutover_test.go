package admin

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresRouteCutoverOrdersConfigurationAndUserChanges(t *testing.T) {
	f := newSplitIntegration(t)
	if err := f.s.ensureInvestigation(f.ctx); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = lockRouteCutover(ctx, tx, []string{"v2_server_vmess"}, true); err != nil {
		t.Fatal(err)
	}
	// Normal subscription reads are allowed during the cutover. Neither legacy
	// writers nor a deleted account can slip past the comparison and commit.
	var active bool
	if err = f.db.QueryRowContext(ctx, "SELECT enabled FROM v2_entry_routing WHERE id=1").Scan(&active); err != nil || active {
		t.Fatal(active, err)
	}
	for _, s := range []string{
		"UPDATE v2_server_vmess SET host='old.example' WHERE id=7",
		"DELETE FROM v2_user WHERE id=5",
		"UPDATE v2_node_address_group SET enabled=0 WHERE id=1",
	} {
		writer, err := f.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writer.ExecContext(ctx, "SET LOCAL lock_timeout='120ms'"); err != nil {
			writer.Rollback()
			t.Fatal(err)
		}
		_, err = writer.ExecContext(ctx, s)
		writer.Rollback()
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" {
			t.Fatalf("write during cutover %s: %v", s, err)
		}
	}
}
