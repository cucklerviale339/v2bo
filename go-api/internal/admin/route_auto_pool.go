package admin

import (
	"context"
	"database/sql"
	"errors"
)

type autoPoolHost struct {
	Host   string
	Pool   []routeEndpoint
	Checks []routeEndpoint
}

// Never combine different ports of one IP or let pool results overrule
// an existing entry monitor. Each idle pool target is checked independently.
func standbyChecks(pool, current []routeEndpoint, port int64) (autoPoolHost, string) {
	var candidate autoPoolHost
	for _, d := range pool {
		if d.Port == port {
			candidate.Pool = append(candidate.Pool, d)
		}
	}
	status := primaryHealth(candidate.Pool).Status
	if len(current) != 0 && current[0].Source == "entry" {
		candidate.Checks = current
		entry := primaryHealth(current)
		// Both callers have already excluded all occupied/cooling addresses.
		// An abandoned check on a different port is not evidence about this
		// target. Retire it only if the allocation is actually committed.
		if current[0].Disabled || entry.Port > 0 && entry.Port != port {
			return candidate, status
		}
		if entry.Status == "unhealthy" {
			return candidate, "unhealthy"
		}
		if status == "healthy" && (entry.Port != port || entry.Status != "healthy") {
			return candidate, "unknown"
		}
	}
	return candidate, status
}

func autoPoolIdentity(items []autoPoolHost) []autoPoolHost {
	out := make([]autoPoolHost, len(items))
	for i, x := range items {
		out[i] = autoPoolHost{Host: x.Host, Pool: autoCheckIdentity(x.Pool), Checks: autoCheckIdentity(x.Checks)}
	}
	return out
}

// A zero port is exclusive to stage creation. Failover and splitting always
// require the source's primary check port, regardless of node service ports.
func (s *DBService) autoAvailable(ctx context.Context, tx *sql.Tx, port, at int64, limit int) ([]autoPoolHost, error) {
	refs, err := scopedRouteResources(ctx, tx, at)
	if err != nil {
		return nil, err
	}
	return s.availableWithResources(ctx, tx, port, at, limit, refs)
}

func (s *DBService) availableWithResources(ctx context.Context, tx *sql.Tx, port, at int64, limit int, refs routeResources) ([]autoPoolHost, error) {
	if limit <= 0 || port < 0 || port > 65535 {
		return nil, nil
	}
	type target struct {
		host string
		port int64
	}
	var targets []target
	err := scanRouteRows(ctx, tx, `SELECT t.host,t.port FROM v2_dispatch_check_target t
  WHERE t.enabled AND t.kind='pool' AND ($1::bigint=0 OR t.port=$1)
  ORDER BY t.sort,EXISTS(SELECT FROM v2_dispatch_monitor m WHERE m.host=t.host),t.id`, func(row *sql.Rows) error {
		var item target
		if err := row.Scan(&item.host, &item.port); err != nil {
			return err
		}
		if len(refs[routeHealthHost(item.host)]) == 0 {
			targets = append(targets, item)
		}
		return nil
	}, port)
	if err != nil || len(targets) == 0 {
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
	seen := map[string]bool{}
	for _, item := range targets {
		key := routeHealthHost(item.host)
		if seen[key] {
			continue
		}
		candidate, status := standbyChecks(inventory[key], monitors[key], item.port)
		if status != "healthy" {
			continue
		}
		candidate.Host = item.host
		out = append(out, candidate)
		seen[key] = true
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// Preserve the selected target when pool priorities change. Only pool rows
// use this key. Run scopes, in-use monitors and subscription ports are untouched.
// Preview rolls back the pin, and apply recomputes the selection first.
func pinAutomaticPoolPort(ctx context.Context, tx *sql.Tx, c RouteCommand) error {
	if c.Action == "move" {
		return nil
	}
	if c.autoPoolPort < 1 || c.autoPoolPort > 65535 || c.Host == "" {
		return errors.New("未选定备用入口检测端口")
	}
	for _, host := range []string{c.Host, c.ReserveHost} {
		if host == "" {
			continue
		}
		var oldID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM v2_dispatch_monitor
 WHERE host=$1 AND (deleted OR NOT enabled OR check_port<>$2)`, host, c.autoPoolPort).Scan(&oldID)
		if err == nil {
			if err = lockPoolMonitorProbes(ctx, tx); err != nil {
				return err
			}
			if err = retireUnusedPoolMonitor(ctx, tx, oldID); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var selected int
		err = tx.QueryRowContext(ctx, `WITH pinned AS (
 UPDATE v2_dispatch_check_target SET scope=CASE WHEN port=$2 THEN
   jsonb_set(scope,'{route_check_port}',to_jsonb(port)) ELSE scope-'route_check_port' END
 WHERE kind='pool' AND host=$1 AND ((port=$2 AND enabled) OR scope ? 'route_check_port')
 RETURNING port,enabled)
 SELECT count(*) FROM pinned WHERE port=$2 AND enabled`, host, c.autoPoolPort).Scan(&selected)
		if err != nil {
			return err
		}
		if selected != 1 {
			return errors.New("备用入口检测端口已变化，请重新评估")
		}
	}
	return nil
}
