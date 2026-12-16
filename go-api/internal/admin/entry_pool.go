package admin

import (
	"context"
	"database/sql"
	"time"
)

// Use identical resource and health checks in the picker, review and commit.
// Lock only the selected target at commit. Read all probe states in one query.
func (s *DBService) entryPool(ctx context.Context, tx *sql.Tx, refs map[string][]string, g entryGroup, target int64) ([]DispatchPoolSave, error) {
	query := `SELECT t.id,t.host,t.port,t.check_interval_sec,t.tcp_timeout_ms,t.global_compatible,
 p.id,p.last_heartbeat_at,b.success,b.reported_at,COALESCE(b.streak,0)
 FROM v2_dispatch_check_target t CROSS JOIN v2_dns_probe p
 LEFT JOIN v2_dispatch_check_binding b ON b.target_id=t.id AND b.probe_id=p.id
 WHERE t.kind='pool' AND t.enabled AND t.port=$1 AND ($2::bigint=0 OR t.id=$2)
 AND (t.global_compatible OR $3<>'global') AND p.enabled=1
 ORDER BY t.sort,EXISTS(SELECT 1 FROM v2_dispatch_monitor m WHERE m.host=t.host),t.id,p.id`
	rows, err := tx.QueryContext(ctx, query, g.Port, target, g.Scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DispatchPoolSave{}
	seen := map[string]bool{}
	var current DispatchPoolItem
	now := time.Now().Unix()
	flush := func() {
		if current.ID == 0 || seen[current.IP] || current.IP == g.Host || len(refs[current.IP]) > 0 {
			return
		}
		if _, ok := classifyDispatchPool(current); ok {
			out = append(out, current.DispatchPoolSave)
			seen[current.IP] = true
		}
	}
	for rows.Next() {
		var x DispatchPoolSave
		var state DispatchCheckState
		var hb, at sql.NullInt64
		var success sql.NullBool
		if err = rows.Scan(&x.ID, &x.IP, &x.Port, &x.CheckIntervalSec, &x.TCPTimeoutMS, &x.GlobalCompatible, &state.ProbeID, &hb, &success, &at, &state.ConsecutiveSuccess); err != nil {
			return nil, err
		}
		if current.ID != x.ID {
			flush()
			current = DispatchPoolItem{DispatchPoolSave: x}
			current.Enabled = true
		}
		state.Online = dnsProbeHeartbeatFresh(hb, now, defaultProbeOfflineSec)
		state.Stale = s.dispatchProbeResetBlocked(state.ProbeID) || !dispatchPoolStateFresh(at, now, x.CheckIntervalSec, x.TCPTimeoutMS)
		if success.Valid {
			v := success.Bool
			state.Success = &v
		}
		current.States = append(current.States, state)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	flush()
	return out, nil
}
