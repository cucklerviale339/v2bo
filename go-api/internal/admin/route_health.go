package admin

import (
	"context"
	"database/sql"
	"net/netip"
	"sort"
)

// An endpoint represents a real probe target at a single TCP port. The current
// version/session is part of the evidence, including for a pool candidate.
type routeEndpoint struct {
	dispatchSplitCandidate
	Port, Streak        int64
	Source, IP, ProbeIP string
	Known               bool
}

// Prefer configured continuous checks. Only use a pool target for a port that
// isn't already being checked by its entry monitor. A missing/disabled probe
// must never be made healthy by an unrelated port or an old run.
const routeCheckQuery = `WITH monitors AS (
 SELECT m.id,m.id AS monitor_id,m.check_port AS port,m.version,m.check_interval_sec,m.tcp_timeout_ms,m.host
 FROM v2_dispatch_monitor m WHERE ($1='' OR m.host=$1) AND m.enabled AND NOT m.deleted AND NOT $2::boolean
 UNION ALL
 SELECT p.id,m.id,p.port,m.version,m.check_interval_sec,m.tcp_timeout_ms,m.host
 FROM v2_dispatch_monitor_port p JOIN v2_dispatch_monitor m ON m.id=p.monitor_id
 WHERE ($1='' OR m.host=$1) AND m.enabled AND NOT m.deleted AND NOT $2::boolean
), active AS (
 SELECT t.id,t.port,t.version,t.check_interval_sec,t.tcp_timeout_ms,
  p.id AS probe_id,p.enabled,p.last_heartbeat_at,b.run_id,p.public_ip,
  COALESCE(st.sequence,sp.sequence) AS sequence,COALESCE(st.success,sp.success) AS success,
  COALESCE(st.error,sp.error) AS error,COALESCE(st.resolved_ip,sp.resolved_ip) AS resolved_ip,
  COALESCE(st.reported_at,sp.reported_at) AS reported_at,0 AS streak,'entry' AS source,t.host
 FROM monitors t LEFT JOIN v2_dispatch_monitor_probe b ON b.monitor_id=t.monitor_id
 LEFT JOIN v2_dns_probe p ON p.id=b.probe_id
 LEFT JOIN v2_dispatch_monitor_state st ON st.monitor_id=t.id AND st.probe_id=b.probe_id AND st.version=t.version
 LEFT JOIN v2_dispatch_monitor_port_state sp ON sp.target_id=t.id AND sp.probe_id=b.probe_id AND sp.version=t.version
 UNION ALL
 SELECT t.id,t.port,t.version,t.check_interval_sec,t.tcp_timeout_ms,
  p.id,p.enabled,p.last_heartbeat_at,b.session,p.public_ip,b.sequence,b.success,b.error,b.resolved_ip,b.reported_at,b.streak,'pool',t.host
 FROM v2_dispatch_check_target t LEFT JOIN v2_dns_probe p ON p.enabled=1
 LEFT JOIN v2_dispatch_check_binding b ON b.target_id=t.id AND b.probe_id=p.id
 WHERE ($1='' OR t.host=$1) AND t.enabled AND t.kind='pool' AND NOT EXISTS(SELECT FROM monitors m WHERE m.host=t.host AND m.port=t.port)
)
 SELECT id,port,version,check_interval_sec,tcp_timeout_ms,COALESCE(probe_id,0),COALESCE(enabled,0),last_heartbeat_at,
 COALESCE(run_id,0),COALESCE(sequence,0),success,COALESCE(error,''),COALESCE(resolved_ip,''),reported_at,COALESCE(streak,0),source,COALESCE(public_ip,''),host
 FROM active ORDER BY host,port,id,probe_id`

func (s *DBService) routeChecks(ctx context.Context, tx *sql.Tx, host string, at int64) ([]routeEndpoint, error) {
	host = routeHealthHost(host)
	if host == "" {
		return nil, nil
	}
	return s.readRouteEndpoints(ctx, tx, host, at, false)
}

func routeHealthHost(host string) string {
	host = normalizeDispatchMonitorHost(host)
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	}
	return host
}

func (s *DBService) readRouteEndpoints(ctx context.Context, tx *sql.Tx, host string, at int64, poolOnly bool) ([]routeEndpoint, error) {
	rows, err := tx.QueryContext(ctx, routeCheckQuery, host, poolOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []routeEndpoint{}
	for rows.Next() {
		var d routeEndpoint
		var live, reported sql.NullInt64
		var success sql.NullBool
		var enabled int64
		if err = rows.Scan(&d.ID, &d.Port, &d.Version, &d.Interval, &d.Timeout, &d.ProbeID, &enabled, &live, &d.RunID, &d.Sequence, &success, &d.Error, &d.IP, &reported, &d.Streak, &d.Source, &d.ProbeIP, &d.Host); err != nil {
			return nil, err
		}
		d.Success = success.Bool
		d.Reported = reported.Int64
		d.Known = enabled == 1 && d.ProbeID > 0 && d.RunID > 0 && d.Sequence > 0 && success.Valid &&
			live.Int64 <= at && reported.Int64 <= at && dnsProbeHeartbeatFresh(live, at, defaultProbeOfflineSec) &&
			dispatchPoolStateFresh(reported, at, d.Interval, d.Timeout) && !s.dispatchProbeResetBlocked(d.ProbeID)
		out = append(out, d)
	}
	return out, rows.Err()
}

// A board can contain thousands of references to the same endpoint. Fetch the
// current probe states once in this transaction and test each scope separately.
func (s *DBService) routeHealthLookup(ctx context.Context, tx *sql.Tx, at int64) (func(string, []int64) string, error) {
	byHost, err := s.routeEndpointIndex(ctx, tx, at, false)
	if err != nil {
		return nil, err
	}
	return func(host string, ports []int64) string { return coverageHealth(byHost[routeHealthHost(host)], ports) }, nil
}

func (s *DBService) routeEndpointIndex(ctx context.Context, tx *sql.Tx, at int64, poolOnly bool) (map[string][]routeEndpoint, error) {
	all, err := s.readRouteEndpoints(ctx, tx, "", at, poolOnly)
	if err != nil {
		return nil, err
	}
	byHost := map[string][]routeEndpoint{}
	for _, d := range all {
		key := routeHealthHost(d.Host)
		byHost[key] = append(byHost[key], d)
	}
	return byHost, nil
}

// A failed known line takes precedence over missing coverage. A healthy result
// requires positive evidence for every requested port on every attached probe.
// Explicit invalid ports indicate an unresolved range, not a wildcard.
func coverageHealth(checks []routeEndpoint, ports []int64) string {
	if len(ports) == 0 {
		return "unknown"
	}
	required := map[int64]bool{}
	for _, p := range ports {
		required[p] = false
	}
	unknown := false
	for _, d := range checks {
		if _, ok := required[d.Port]; !ok {
			continue
		}
		required[d.Port] = true
		if !d.Known {
			unknown = true
			continue
		}
		if !d.Success {
			return "unhealthy"
		}
		if d.Source == "pool" && d.Streak < 2 {
			unknown = true
		}
	}
	if unknown {
		return "unknown"
	}
	for p, covered := range required {
		if p <= 0 || p > 65535 || !covered {
			return "unknown"
		}
	}
	return "healthy"
}

func (s *DBService) routeHealth(ctx context.Context, tx *sql.Tx, host string, ports []int64, at int64) (string, error) {
	if len(ports) == 0 {
		return "unknown", nil
	}
	checks, err := s.routeChecks(ctx, tx, host, at)
	if err != nil {
		return "", err
	}
	return coverageHealth(checks, ports), nil
}

func selectRouteChecks(checks []routeEndpoint, ports []int64) []routeEndpoint {
	selected := map[int64]bool{}
	for _, p := range ports {
		selected[p] = true
	}
	out := make([]routeEndpoint, 0, len(checks))
	for _, d := range checks {
		if selected[d.Port] {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.ProbeID < b.ProbeID
	})
	return out
}
