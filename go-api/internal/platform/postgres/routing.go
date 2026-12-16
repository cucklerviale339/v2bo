package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

//go:embed route_plan.sql
var routePlanSchema string

//go:embed route_sample.sql
var routeSampleSchema string

//go:embed route_health.sql
var routeHealthSchema string

// RoutingActive is deliberately database scoped. An environment variable or a
// missing row must never send a migrated subscriber back through old rules.
func RoutingActive(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT enabled FROM v2_entry_routing WHERE id=1`)
	if err != nil {
		return false, fmt.Errorf("读取下发模式: %w", err)
	}
	defer rows.Close()
	var active bool
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return false, err
		}
		return false, fmt.Errorf("下发模式缺失")
	}
	if err = rows.Scan(&active); err != nil {
		return false, err
	}
	return active, rows.Err()
}
