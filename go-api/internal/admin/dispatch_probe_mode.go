package admin

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

const (
	ProbeModeSelected = "selected"
	ProbeModeAll      = "all"
)

// Probe changes, pool changes and monitor saves must see one membership and
// one capacity budget. DNS-only installations need not initialize dispatch.
func beginProbeChange(ctx context.Context, db *sql.DB) (*sql.Tx, bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	var ready bool
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err == nil {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_attribute
            WHERE attrelid=to_regclass('v2_dispatch_monitor') AND attname='probe_mode' AND NOT attisdropped)
            AND to_regclass('v2_dispatch_monitor_probe') IS NOT NULL
            AND to_regclass('v2_dispatch_check_target') IS NOT NULL`).Scan(&ready)
	}
	if err != nil {
		tx.Rollback()
		return nil, false, err
	}
	return tx, ready, nil
}

func enabledMonitorProbeIDs(ctx context.Context, tx *sql.Tx) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM v2_dns_probe WHERE enabled=1 ORDER BY id FOR SHARE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Reconcile on startup (pid=0) and in the transaction that creates or toggles
// a probe. Manual assignments are never inferred from a count, even zero.
// The run floor prevents reports queued before a disable/enable cycle from
// matching a newly materialized binding. Leave all other probes' runs intact.
func syncAutoProbeBindings(ctx context.Context, tx *sql.Tx, pid int64) error {
	if _, err := tx.ExecContext(ctx, `WITH detached AS (
        DELETE FROM v2_dispatch_monitor_probe b USING v2_dispatch_monitor m,v2_dns_probe p
        WHERE b.monitor_id=m.id AND b.probe_id=p.id AND m.probe_mode='all'
          AND ($1::bigint=0 OR p.id=$1) AND p.enabled=0
        RETURNING b.probe_id,b.run_id)
        INSERT INTO v2_dns_probe_activity(probe_id,dispatch_run_floor)
        SELECT probe_id,max(run_id)+1 FROM detached GROUP BY probe_id
        ON CONFLICT(probe_id) DO UPDATE SET dispatch_run_floor=GREATEST(v2_dns_probe_activity.dispatch_run_floor,EXCLUDED.dispatch_run_floor)`, pid); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id,run_id)
        SELECT m.id,p.id,COALESCE(a.dispatch_run_floor,1) FROM v2_dispatch_monitor m CROSS JOIN v2_dns_probe p
        LEFT JOIN v2_dns_probe_activity a ON a.probe_id=p.id
        WHERE m.probe_mode='all' AND m.enabled AND NOT m.deleted AND p.enabled=1 AND ($1::bigint=0 OR p.id=$1)
        ORDER BY m.id,p.id ON CONFLICT(monitor_id,probe_id) DO NOTHING`, pid)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	return checkDispatchCapacity(ctx, tx)
}

// A dedicated bulk operation only updates the probe policy, without overwriting
// each monitor's individual ports, timings, enabled state or routing scope.
type DispatchProbeModeTarget struct {
	ID      int64  `json:"id"`
	Host    string `json:"host"`
	Version int64  `json:"version"`
}

func (s *DBService) EnableAutomaticMonitorProbes(ctx context.Context, targets []DispatchProbeModeTarget) error {
	if len(targets) == 0 || len(targets) > 500 {
		return fmt.Errorf("%w: 请选择 1 至 500 个已启用的入口监控", ErrDNSProbeInvalidRequest)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].ID < targets[j].ID })
	ids := make([]int64, len(targets))
	for i, t := range targets {
		if t.ID <= 0 || t.Version <= 0 || t.Host == "" || i > 0 && ids[i-1] == t.ID {
			return fmt.Errorf("%w: 监控编号、地址或版本无效", ErrDNSProbeInvalidRequest)
		}
		ids[i] = t.ID
	}
	if err := s.ensureDispatchMonitorSchema(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
		return err
	}
	if err = lockPoolMonitorProbes(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,host,version FROM v2_dispatch_monitor
        WHERE id=ANY($1::bigint[]) AND enabled AND NOT deleted AND probe_mode='selected' ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return err
	}
	n := 0
	for rows.Next() {
		var t DispatchProbeModeTarget
		if err = rows.Scan(&t.ID, &t.Host, &t.Version); err != nil {
			rows.Close()
			return err
		}
		if n >= len(targets) || t != targets[n] {
			break
		}
		n++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if n != len(targets) {
		return fmt.Errorf("%w: 所选监控已变更或停用，本次均未修改，请刷新后重试", ErrDNSProbeInvalidRequest)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_monitor SET probe_mode='all',version=version+1 WHERE id=ANY($1::bigint[])`, ids); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM v2_dispatch_monitor_probe WHERE monitor_id=ANY($1::bigint[])`, ids); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO v2_dispatch_monitor_probe(monitor_id,probe_id)
        SELECT m.id,p.id FROM v2_dispatch_monitor m CROSS JOIN v2_dns_probe p
        WHERE m.id=ANY($1::bigint[]) AND p.enabled=1 ORDER BY m.id,p.id`, ids); err != nil {
		return err
	}
	if err = checkDispatchCapacity(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
