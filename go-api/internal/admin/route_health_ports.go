package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// Extra TCP checks use the existing entry-monitor transport, evidence history,
// probe membership and session. Distinct target IDs keep delayed results from
// a removed (or removed and re-added) port out of another port's history.
const dispatchPortOffset int64 = 1 << 59

const dispatchPortSchema = `
CREATE TABLE IF NOT EXISTS v2_dispatch_monitor_port (
    id bigint GENERATED ALWAYS AS IDENTITY (START WITH 576460752303423488 MAXVALUE 1152921504606846975) PRIMARY KEY,
    monitor_id bigint NOT NULL REFERENCES v2_dispatch_monitor(id) ON DELETE CASCADE,
    port integer NOT NULL CHECK(port BETWEEN 1 AND 65535),
    UNIQUE(monitor_id,port), UNIQUE(id,monitor_id)
);
CREATE TABLE IF NOT EXISTS v2_dispatch_monitor_port_state (
    target_id bigint NOT NULL, monitor_id bigint NOT NULL, probe_id bigint NOT NULL,
    version bigint NOT NULL, sequence bigint NOT NULL, success boolean NOT NULL,
    latency_ms integer,error text NOT NULL DEFAULT '',resolved_ip text NOT NULL DEFAULT '',reported_at bigint NOT NULL,
    PRIMARY KEY(target_id,probe_id),
    FOREIGN KEY(target_id,monitor_id) REFERENCES v2_dispatch_monitor_port(id,monitor_id) ON DELETE CASCADE,
    FOREIGN KEY(monitor_id,probe_id) REFERENCES v2_dispatch_monitor_probe(monitor_id,probe_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS entry_monitor_port_state_binding ON v2_dispatch_monitor_port_state(monitor_id,probe_id)
`

type DispatchMonitorPort struct {
	Port   int64                  `json:"port"`
	Health string                 `json:"health"`
	States []DispatchMonitorState `json:"states"`
}

func normalizeAdditionalPorts(req *DispatchMonitorSaveRequest) error {
	if len(req.AdditionalPorts) > 64 {
		return fmt.Errorf("%w: 最多配置 64 个附加端口", ErrDNSProbeInvalidRequest)
	}
	seen := map[int64]bool{req.CheckPort: true}
	for _, p := range req.AdditionalPorts {
		if p < 1 || p > 65535 || seen[p] {
			return fmt.Errorf("%w: 附加端口应为 1–65535 的整数，且不能与主端口或其他端口重复", ErrDNSProbeInvalidRequest)
		}
		seen[p] = true
	}
	sort.Slice(req.AdditionalPorts, func(i, j int) bool { return req.AdditionalPorts[i] < req.AdditionalPorts[j] })
	return nil
}

// Called after the shared dispatch lock and validation of the submitted probes.
// Saving an extra port alone must leave the primary version, bindings, runs,
// current state and all existing extra targets untouched.
func existingMonitorConfig(ctx context.Context, tx *sql.Tx, req DispatchMonitorSaveRequest) (int64, bool, error) {
	var id, port int64
	var active, same bool
	err := tx.QueryRowContext(ctx, `SELECT m.id,m.check_port,m.enabled AND NOT m.deleted,
    NOT m.deleted AND (m.check_port,m.enabled,m.check_interval_sec,m.tcp_timeout_ms)=($2,$3,$4,$5)
    AND ARRAY(SELECT b.probe_id FROM v2_dispatch_monitor_probe b WHERE b.monitor_id=m.id ORDER BY b.probe_id) =
        COALESCE($6::bigint[],ARRAY[]::bigint[]) AND m.probe_mode=$7
    FROM v2_dispatch_monitor m WHERE m.host=$1 FOR UPDATE`,
		req.Host, req.CheckPort, req.Enabled, req.CheckIntervalSec, req.TCPTimeoutMS, req.ProbeIDs, req.ProbeMode).Scan(&id, &port, &active, &same)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if port != req.CheckPort {
		var held bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_investigation_group
            g WHERE active AND (address_id>0 OR `+routeFeedbackSQL+`) AND (host=$1 OR temporary_host=$1))
            OR EXISTS(SELECT FROM v2_entry_maintenance WHERE host=$1)`, req.Host).Scan(&held); err != nil {
			return 0, false, err
		}
		if active || held {
			return 0, false, fmt.Errorf("%w: 该入口仍在使用，请保留主端口，并添加附加检查端口", ErrDNSProbeInvalidRequest)
		}
	}
	return id, same, nil
}

func saveDispatchPorts(ctx context.Context, tx *sql.Tx, id int64, req DispatchMonitorSaveRequest) error {
	if req.AdditionalPorts == nil {
		// An old client can omit the field. A new primary must not duplicate
		// an existing extra target while retaining an unrelated stale state.
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_monitor_port WHERE monitor_id=$1 AND port=$2)`, id, req.CheckPort).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return fmt.Errorf("%w: 新主端口已在附加端口中，请先核对", ErrDNSProbeInvalidRequest)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_monitor_port WHERE monitor_id=$1 AND NOT (port=ANY($2::bigint[]))`, id, req.AdditionalPorts); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_monitor_port(monitor_id,port)
        SELECT $1,port FROM unnest($2::bigint[]) AS p(port)
        ON CONFLICT(monitor_id,port) DO NOTHING`, id, req.AdditionalPorts)
	return err
}

func (s *DBService) appendDispatchPorts(ctx context.Context, q dispatchQueryer, monitors []DispatchMonitor, at int64) error {
	byID := map[int64]*DispatchMonitor{}
	for i := range monitors {
		if monitors[i].ID > 0 {
			byID[monitors[i].ID] = &monitors[i]
		}
	}
	if len(byID) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT t.monitor_id,t.port,COALESCE(p.id,0),COALESCE(p.name,''),COALESCE(p.enabled,0),p.last_heartbeat_at,
    st.success,st.latency_ms,COALESCE(st.error,''),COALESCE(st.resolved_ip,''),st.reported_at
    FROM v2_dispatch_monitor_port t JOIN v2_dispatch_monitor m ON m.id=t.monitor_id
    LEFT JOIN v2_dispatch_monitor_probe b ON b.monitor_id=t.monitor_id LEFT JOIN v2_dns_probe p ON p.id=b.probe_id
    LEFT JOIN v2_dispatch_monitor_port_state st ON st.target_id=t.id AND st.probe_id=b.probe_id AND st.version=m.version
    ORDER BY t.monitor_id,t.port,p.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, port, enabled int64
		var state DispatchMonitorState
		var heartbeat, reported, latency sql.NullInt64
		var success sql.NullBool
		if err = rows.Scan(&id, &port, &state.ProbeID, &state.ProbeName, &enabled, &heartbeat, &success, &latency, &state.Error, &state.ResolvedIP, &reported); err != nil {
			return err
		}
		m := byID[id]
		if m == nil {
			continue
		}
		if len(m.Ports) == 0 || m.Ports[len(m.Ports)-1].Port != port {
			m.Ports = append(m.Ports, DispatchMonitorPort{Port: port, States: []DispatchMonitorState{}})
		}
		if state.ProbeID == 0 {
			continue
		}
		d := &m.Ports[len(m.Ports)-1]
		state.Online = enabled == 1 && dnsProbeHeartbeatFresh(heartbeat, at, defaultProbeOfflineSec)
		state.Stale = !m.Enabled || m.Deleted || !state.Online || s.dispatchProbeResetBlocked(state.ProbeID) || !dispatchPoolStateFresh(reported, at, m.CheckIntervalSec, m.TCPTimeoutMS)
		if reported.Valid {
			state.ReportedAt = &reported.Int64
		}
		if !state.Stale && success.Valid {
			state.Success = &success.Bool
		}
		if !state.Stale && latency.Valid {
			state.LatencyMS = &latency.Int64
		}
		d.States = append(d.States, state)
	}
	for _, m := range byID {
		for i := range m.Ports {
			m.Ports[i].Health = extraPortHealth(m.Ports[i].States)
		}
	}
	return rows.Err()
}

func extraPortHealth(states []DispatchMonitorState) string {
	if len(states) == 0 {
		return "unknown"
	}
	result := "healthy"
	for _, v := range states {
		if !v.Online || v.Stale || v.Success == nil {
			result = "unknown"
			continue
		}
		if !*v.Success {
			return "unhealthy"
		}
	}
	return result
}

// The probe itself is already locked by ReportDispatchProbeResults.
func reportAdditionalPort(ctx context.Context, tx *sql.Tx, probeID int64, r DNSProbeResult, sequence, now int64, summary *DNSProbeReportResult, hist *dispatchHistoryBatch) error {
	var version, session, monitor int64
	var host string
	err := tx.QueryRowContext(ctx, `SELECT m.version,b.run_id,m.id,m.host FROM v2_dispatch_monitor_port t
     JOIN v2_dispatch_monitor m ON m.id=t.monitor_id JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id
     WHERE t.id=$1 AND b.probe_id=$2 AND m.enabled AND NOT m.deleted FOR SHARE OF m,b,t`, r.TargetID, probeID).Scan(&version, &session, &monitor, &host)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (version != r.TargetVersion || session != r.RunID || hist.retired(host))) {
		summary.Skipped++
		return nil
	}
	if err != nil {
		return err
	}
	values := dnsProbeStateWriteValues(r)
	result, err := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_monitor_port_state(target_id,monitor_id,probe_id,version,sequence,success,latency_ms,error,resolved_ip,reported_at)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(target_id,probe_id) DO UPDATE SET
    version=EXCLUDED.version,sequence=EXCLUDED.sequence,success=EXCLUDED.success,latency_ms=EXCLUDED.latency_ms,
    error=EXCLUDED.error,resolved_ip=EXCLUDED.resolved_ip,reported_at=EXCLUDED.reported_at
    WHERE v2_dispatch_monitor_port_state.version<>EXCLUDED.version OR v2_dispatch_monitor_port_state.sequence<EXCLUDED.sequence`,
		r.TargetID, monitor, probeID, version, sequence, *r.Success, values.Latency, values.Error, r.ResolvedIP, now)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		summary.Duplicates++
		return nil
	}
	summary.Accepted++
	hist.add("entry", probeID, r, now, 0)
	return nil
}
