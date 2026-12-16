package admin

import (
	"context"
	"database/sql"
)

type autoPoolHost struct {
	Host   string
	Pool   []routeEndpoint
	Checks []routeEndpoint
}

func standbyHealth(pool, current []routeEndpoint, ports []int64) string {
	a, b := coverageHealth(pool, ports), coverageHealth(current, ports)
	if a == "unhealthy" || b == "unhealthy" {
		return "unhealthy"
	}
	if a != "healthy" || b != "healthy" {
		return "unknown"
	}
	return "healthy"
}

func autoPoolIdentity(items []autoPoolHost) []autoPoolHost {
	out := make([]autoPoolHost, len(items))
	for i, x := range items {
		out[i] = autoPoolHost{Host: x.Host, Pool: autoCheckIdentity(x.Pool), Checks: autoCheckIdentity(x.Checks)}
	}
	return out
}

// Reserve only an unused address with explicit healthy targets at *all* ports.
// Existing monitor probes cannot substitute for missing pool checks; conversely
// a recent negative result on the active monitor vetoes recycling a pool host.
func (s *DBService) autoAvailable(ctx context.Context, tx *sql.Tx, ports []int64, at int64, limit int) ([]autoPoolHost, error) {
	if limit <= 0 || len(ports) == 0 || ports[0] <= 0 {
		return nil, nil
	}
	refs, err := scopedRouteResources(ctx, tx, at)
	if err != nil {
		return nil, err
	}
	return s.availableWithResources(ctx, tx, ports, at, limit, refs)
}

func (s *DBService) availableWithResources(ctx context.Context, tx *sql.Tx, ports []int64, at int64, limit int, refs routeResources) ([]autoPoolHost, error) {
	var hosts []string
	err := scanRouteRows(ctx, tx, `SELECT t.host FROM v2_dispatch_check_target t
  WHERE t.enabled AND t.kind='pool' AND t.port=ANY($1::bigint[])
  GROUP BY t.host HAVING count(DISTINCT t.port)=$2
  ORDER BY min(t.sort),EXISTS(SELECT FROM v2_dispatch_monitor m WHERE m.host=t.host),min(t.id)`, func(row *sql.Rows) error {
		var host string
		if err := row.Scan(&host); err != nil {
			return err
		}
		if len(refs[routeHealthHost(host)]) == 0 {
			hosts = append(hosts, host)
		}
		return nil
	}, ports, len(ports))
	if err != nil || len(hosts) == 0 {
		return nil, err
	}
	inventory, err := s.routeEndpointIndex(ctx, tx, at, true)
	if err != nil {
		return nil, err
	}
	monitors, err := s.routeEndpointIndex(ctx, tx, at, false)
	if err != nil {
		return nil, err
	}
	var out []autoPoolHost
	for _, host := range hosts {
		pool := inventory[routeHealthHost(host)]
		current := monitors[routeHealthHost(host)]
		if standbyHealth(pool, current, ports) != "healthy" {
			continue
		}
		out = append(out, autoPoolHost{host, selectRouteChecks(pool, ports), selectRouteChecks(current, ports)})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
