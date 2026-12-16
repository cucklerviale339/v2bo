package admin

import (
	"context"
	"database/sql"
	"net/netip"
)

// An endpoint represents a real probe target at a single TCP port. The current
// version/session is part of the evidence, including for a pool candidate.
type routeEndpoint struct {
	dispatchSplitCandidate
	Port, Streak        int64
	Source, IP, ProbeIP string
	Known               bool
	Disabled            bool `json:",omitempty"`
}

// Routing uses one configured check per host, independent of subscription
// ports. An entry takes precedence even when disabled, stale or failing.
// Additional ports remain visible in monitor diagnostics and one-shot runs.
// The pool-only inventory returns every target for explicit candidate selection.
const routeCheckQuery = `WITH monitors AS (
 SELECT m.* FROM v2_dispatch_monitor m
 WHERE NOT $2::boolean AND ($1='' OR m.host=$1) AND NOT m.deleted
), pool AS (
 SELECT t.*,row_number() OVER (PARTITION BY t.host ORDER BY
   (t.scope ? 'route_check_port') DESC,t.sort,t.id) AS priority
 FROM v2_dispatch_check_target t
 WHERE ($1='' OR t.host=$1) AND t.kind='pool'
 AND (t.enabled OR (NOT $2::boolean AND t.scope ? 'route_check_port'))
 AND NOT EXISTS(SELECT FROM monitors m WHERE m.host=t.host)
), active AS (
 SELECT m.id,m.check_port AS port,m.version,m.check_interval_sec,m.tcp_timeout_ms,
  p.id AS probe_id,p.enabled,p.last_heartbeat_at,b.run_id,p.public_ip,
  st.sequence,st.success,st.error,st.resolved_ip,st.reported_at,0 AS streak,'entry' AS source,m.host,NOT m.enabled AS disabled
 FROM monitors m LEFT JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id AND m.enabled
 LEFT JOIN v2_dns_probe p ON p.id=b.probe_id
 LEFT JOIN v2_dispatch_monitor_state st ON st.monitor_id=m.id AND st.probe_id=b.probe_id AND st.version=m.version
 UNION ALL
 SELECT t.id,t.port,t.version,t.check_interval_sec,t.tcp_timeout_ms,
  p.id,p.enabled,p.last_heartbeat_at,b.session,p.public_ip,b.sequence,b.success,b.error,b.resolved_ip,b.reported_at,b.streak,'pool',t.host,false
 FROM pool t LEFT JOIN v2_dns_probe p ON p.enabled=1 AND t.enabled
   AND ($2::boolean OR NOT (t.scope ? 'route_check_port') OR t.scope->>'route_check_port'=t.port::text)
 LEFT JOIN v2_dispatch_check_binding b ON b.target_id=t.id AND b.probe_id=p.id
 WHERE $2::boolean OR t.priority=1
)
 SELECT id,port,version,check_interval_sec,tcp_timeout_ms,COALESCE(probe_id,0),COALESCE(enabled,0),last_heartbeat_at,
 COALESCE(run_id,0),COALESCE(sequence,0),success,COALESCE(error,''),COALESCE(resolved_ip,''),reported_at,COALESCE(streak,0),source,COALESCE(public_ip,''),host,disabled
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

func (s *DBService) readRouteEndpoints(ctx context.Context, q dispatchQueryer, host string, at int64, poolOnly bool) ([]routeEndpoint, error) {
	rows, err := q.QueryContext(ctx, routeCheckQuery, host, poolOnly)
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
		if err = rows.Scan(&d.ID, &d.Port, &d.Version, &d.Interval, &d.Timeout, &d.ProbeID, &enabled, &live, &d.RunID, &d.Sequence, &success, &d.Error, &d.IP, &reported, &d.Streak, &d.Source, &d.ProbeIP, &d.Host, &d.Disabled); err != nil {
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

type routeProbeHealth struct {
	Port   int64
	Status string
}

// Read the same primary as the automatic worker once per host for the board
// and for all possible destinations of an administrative change.
func (s *DBService) routeHealthLookup(ctx context.Context, tx *sql.Tx, at int64) (func(string) routeProbeHealth, error) {
	byHost, err := s.routeEndpointIndex(ctx, tx, at, false)
	if err != nil {
		return nil, err
	}
	health := make(map[string]routeProbeHealth, len(byHost))
	for host, checks := range byHost {
		health[host] = primaryHealth(checks)
	}
	return func(host string) routeProbeHealth {
		if result, ok := health[routeHealthHost(host)]; ok {
			return result
		}
		return routeProbeHealth{Status: "unknown"}
	}, nil
}

func (s *DBService) routeEndpointIndex(ctx context.Context, q dispatchQueryer, at int64, poolOnly bool) (map[string][]routeEndpoint, error) {
	all, err := s.readRouteEndpoints(ctx, q, "", at, poolOnly)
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

// Only evidence from a single target may be combined. A known failure
// outweighs a missing peer, but automatic failover needs every peer to fail.
func primaryHealth(checks []routeEndpoint) routeProbeHealth {
	unknown := routeProbeHealth{Status: "unknown"}
	if len(checks) == 0 || checks[0].Port <= 0 || checks[0].Port > 65535 {
		return unknown
	}
	first := checks[0]
	result := routeProbeHealth{Port: first.Port, Status: "healthy"}
	for _, d := range checks {
		if d.Port != first.Port || d.ID != first.ID || d.Host != first.Host || d.Source != first.Source || d.Version != first.Version {
			return unknown
		}
		switch {
		case d.Known && !d.Success:
			result.Status = "unhealthy"
		case !d.Known || d.Source == "pool" && d.Streak < 2:
			if result.Status != "unhealthy" {
				result.Status = "unknown"
			}
		}
	}
	return result
}

func (s *DBService) routeHealth(ctx context.Context, tx *sql.Tx, host string, at int64) (routeProbeHealth, error) {
	checks, err := s.routeChecks(ctx, tx, host, at)
	if err != nil {
		return routeProbeHealth{}, err
	}
	return primaryHealth(checks), nil
}
