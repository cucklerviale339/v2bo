package admin

import (
	"context"
	"database/sql"
)

// Reconcile inside the owner's transaction. Normal writes hold the dispatch
// lock. Preview runs the same logic in a transaction that always rolls back.
// A former check can also be left behind by an upgrade or a DNS alias change.
func reconcileReleasedPool(ctx context.Context, tx *sql.Tx, at int64, protectRollback bool) error {
	var candidates []string
	err := scanRouteRows(ctx, tx, `SELECT DISTINCT t.host
 FROM v2_dispatch_check_target t
 WHERE t.kind='pool' AND (t.scope ? 'route_check_port'
    OR EXISTS(SELECT FROM v2_entry_cooldown c WHERE c.host=t.host)
    OR EXISTS(SELECT FROM v2_dispatch_monitor m WHERE m.host=t.host)
    OR ($1 AND EXISTS(SELECT FROM v2_dispatch_history h WHERE h.source='entry' AND h.host=t.host)))
 ORDER BY t.host`, func(row *sql.Rows) error {
		var host string
		if err := row.Scan(&host); err != nil {
			return err
		}
		candidates = append(candidates, host)
		return nil
	}, protectRollback)
	if err != nil || len(candidates) == 0 {
		return err
	}
	refs, err := scopedRouteResources(ctx, tx, at)
	if err != nil {
		return err
	}
	if protectRollback {
		// A stage may have switched from its legacy host to its ordinary
		// host. Keep its original monitor available for a no-write rollback.
		// The first committed route command closes this rollback window.
		err = scanRouteRows(ctx, tx, `SELECT g.host
 FROM v2_entry_routing r JOIN v2_entry_route_backup b ON b.epoch=r.epoch
 CROSS JOIN LATERAL jsonb_to_recordset(b.baseline->'groups') AS g(host text,monitor bigint)
 WHERE r.id=1 AND r.revision=(b.baseline->>'revision')::bigint AND g.monitor>0`, func(row *sql.Rows) error {
			var host string
			if err := row.Scan(&host); err != nil {
				return err
			}
			refs.add(host, routeResource{Name: "迁移前监控"})
			return nil
		})
		if err != nil {
			return err
		}
	}
	var released []string
	for _, host := range candidates {
		if len(refs[routeHealthHost(host)]) == 0 {
			released = append(released, host)
		}
	}
	if len(released) == 0 {
		return nil
	}
	return clearPoolEntryChecks(ctx, tx, released)
}

func clearPoolEntryChecks(ctx context.Context, tx *sql.Tx, released []string) error {
	if err := lockPoolMonitorProbes(ctx, tx); err != nil {
		return err
	}
	// Delete just the old entry identity. Cascading foreign keys remove its
	// probe bindings, additional ports and both sets of live readings. Late
	// reports carry the old ID, which is never assigned to a new monitor.
	// History is keyed by source as entry and pool target IDs may overlap.
	_, err := tx.ExecContext(ctx, `WITH removed AS (
 DELETE FROM v2_dispatch_monitor WHERE host=ANY($1::text[]) RETURNING id
), runs AS (
 DELETE FROM v2_dispatch_monitor_restart WHERE monitor_id IN (SELECT id FROM removed)
), previous AS (
 DELETE FROM v2_dispatch_history WHERE source='entry' AND host=ANY($1::text[])
), timers AS (
 DELETE FROM v2_entry_cooldown WHERE host=ANY($1::text[])
)
 UPDATE v2_dispatch_check_target SET scope=scope-'route_check_port'
 WHERE kind='pool' AND host=ANY($1::text[]) AND scope ? 'route_check_port'`, released)
	return err
}

// Standalone migration also works on sites that have never run the probe
// service. Create only missing diagnostic tables, never restart probe sessions.
func reconcileMigratedPool(ctx context.Context, tx *sql.Tx, at int64) error {
	var installed, ports, history, restart bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('v2_dispatch_check_target') IS NOT NULL,
 to_regclass('v2_dispatch_monitor_port_state') IS NOT NULL,
 to_regclass('v2_dispatch_history') IS NOT NULL,
 to_regclass('v2_dispatch_monitor_restart') IS NOT NULL`).Scan(&installed, &ports, &history, &restart); err != nil || !installed {
		return err
	}
	if !restart {
		if _, err := tx.ExecContext(ctx, dispatchRestartSchema); err != nil {
			return err
		}
	}
	if !ports {
		if _, err := tx.ExecContext(ctx, dispatchPortSchema); err != nil {
			return err
		}
	}
	if !history {
		for _, stmt := range dispatchHistorySchema {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return reconcileReleasedPool(ctx, tx, at, true)
}

func (s *DBService) reconcilePoolOnStartup(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = acquireInvestigationLock(ctx, tx, true); err != nil {
		return err
	}
	st, err := routeState(ctx, tx)
	if err != nil || !st.Enabled {
		return err
	}
	if err = reconcileMigratedPool(ctx, tx, st.At); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.invalidateDispatchCatalog()
	return nil
}
