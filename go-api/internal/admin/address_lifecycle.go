package admin

import (
	"context"
	"database/sql"
	"time"
)

type AddressUsage struct {
	First, LastHit, LastDirect, Hits, Directs, Days, Idle int64
	Future, Eligible                                      bool
}
type AddressDay struct{ Day, Hits, Directs int64 }

func addressUsage(ctx context.Context, tx *sql.Tx, id int64, out *AddressReport) error {
	out.Usage = map[int64]AddressUsage{}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.host,r.enabled,r.archived_at,GREATEST(o.started_at,r.created_at::bigint,r.updated_at::bigint),
 COALESCE(max(d.last_hit),0),COALESCE(max(d.last_direct),0),
 COALESCE(sum(d.hits) FILTER(WHERE d.day >= $2::bigint-29),0),
 COALESCE(sum(d.directs) FILTER(WHERE d.day >= $2::bigint-29),0)
 FROM v2_node_address_rule r CROSS JOIN v2_address_observation o
 LEFT JOIN v2_address_rule_daily d ON d.rule_id=r.id AND d.group_id=r.group_id
 WHERE r.group_id=$1 GROUP BY r.id,r.host,r.enabled,r.archived_at,r.created_at,r.updated_at,o.started_at`, id, (out.At+28800)/86400)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rule, enabled, archived int64
		var host string
		var row AddressUsage
		if err := rows.Scan(&rule, &host, &enabled, &archived, &row.First, &row.LastHit, &row.LastDirect, &row.Hits, &row.Directs); err != nil {
			return err
		}
		if out.Snapshot == 0 {
			row.Days = max(int64(0), (out.At-row.First)/86400)
			row.Idle = max(int64(0), (out.At-max(row.First, row.LastDirect))/86400)
		}
		st := out.Rules[rule]
		if st != nil {
			row.Future = st.Future
			row.Eligible = out.Snapshot == 0 && out.Enabled && enabled == 1 && archived == 0 && row.Idle >= 30 && st.Direct == 0 && st.Accounts == 0 && !st.Protected && !row.Future && len(st.Dependencies) == 0 && len(out.Linked) == 0 && len(out.RuleRecovery[rule]) == 0
		}
		out.Usage[rule] = row
	}
	return rows.Err()
}
func (s *DBService) addressTrend(ctx context.Context, group, rule int64) (any, error) {
	now, _ := addressClock()
	rows, err := s.db.QueryContext(ctx, `SELECT day,sum(hits),sum(directs) FROM v2_address_rule_daily
 WHERE group_id=$1 AND ($2::bigint=0 OR rule_id=$2) AND day BETWEEN $3::bigint-29 AND $3::bigint GROUP BY day ORDER BY day`, group, rule, (now+28800)/86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []AddressDay
	for rows.Next() {
		var v AddressDay
		if err := rows.Scan(&v.Day, &v.Hits, &v.Directs); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

type CarrierRecord struct {
	ID            int64
	Name, Carrier string
}

func carrierRecords(ctx context.Context, q dispatchQueryer) ([]CarrierRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.id,p.name,COALESCE(c.carrier,'') FROM v2_dns_probe p LEFT JOIN v2_address_probe_carrier c ON p.id=c.probe_id ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []CarrierRecord{}
	for rows.Next() {
		var v CarrierRecord
		if err := rows.Scan(&v.ID, &v.Name, &v.Carrier); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}
func (s *DBService) setCarrier(ctx context.Context, c AddressCommand) (AddressPlan, error) {
	p := AddressPlan{}
	actor, _ := ctx.Value(addressActor{}).(int64)
	if c.Probe < 1 || actor <= 0 || c.Mode != "apply" {
		return p, splitEditInvalid("请选择探针")
	}
	switch c.Carrier {
	case "":
		if _, err := s.db.ExecContext(ctx, "DELETE FROM v2_address_probe_carrier WHERE probe_id=$1", c.Probe); err != nil {
			return p, err
		}
	case "电信", "联通", "移动", "其他":
		result, err := s.db.ExecContext(ctx, `INSERT INTO v2_address_probe_carrier(probe_id,carrier,actor,updated_at)
 SELECT id,$2,$3,$4 FROM v2_dns_probe WHERE id=$1 ON CONFLICT(probe_id) DO UPDATE SET carrier=excluded.carrier,actor=excluded.actor,updated_at=excluded.updated_at`, c.Probe, c.Carrier, actor, time.Now().Unix())
		if err != nil {
			return p, err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return p, splitEditInvalid("探针不存在")
		}
	default:
		return p, splitEditInvalid("请选择运营商")
	}
	s.addressCache.clear()
	return p, nil
}

// Display parent links and actual event metadata separately. A family event
// does not imply that this particular user changed groups at that time.
type AddressPathGroup struct {
	SourceRoot                      int64
	Usual, Temporary                string
	ID, Parent, Root, At            int64
	Role, Name, Host, Origin, Scope string
	Current, Active                 bool
}
type AddressTimeline struct {
	ID, Root, FromGroup, ToGroup, At int64
	Origin, From, To, Kind           string
}
type AddressPathEvent struct {
	ID, Root, Group, At int64
	Kind                string
}

func (s *DBService) addressPath(ctx context.Context, uid int64) (any, error) {
	tx, err := s.addressMemberSnapshot(ctx, uid)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE links AS (
 SELECT g.id,g.parent_id,g.root_id,g.created_at,g.lifecycle_role,g.name,COALESCE(NULLIF(g.ordinary_host,''),NULLIF(g.temporary_host,''),g.host) AS host,g.route_scope,g.active,COALESCE(m.origin_host,'*') origin,0 AS depth,ARRAY[g.id] seen,COALESCE(m.root_id,0) AS source_root,
 CASE WHEN g.ordinary_host<>'' THEN g.ordinary_host WHEN h.source_event=0 THEN h.host ELSE g.host END AS usual,
 CASE WHEN h.source_event=0 AND g.host<>h.host THEN g.host ELSE g.temporary_host END AS temporary
 FROM v2_dispatch_investigation_group g
 LEFT JOIN v2_dispatch_investigation_member m ON m.group_id=g.id AND m.user_id=$1
 LEFT JOIN v2_dispatch_global_member w ON w.group_id=g.id AND w.user_id=$1
 LEFT JOIN v2_entry_maintenance h ON h.group_id=g.id
 WHERE g.active AND (m.user_id IS NOT NULL OR w.user_id IS NOT NULL)
 UNION ALL
 SELECT p.id,p.parent_id,p.root_id,p.created_at,p.lifecycle_role,p.name,p.host,p.route_scope,p.active,l.origin,l.depth+1,array_append(l.seen,p.id),l.source_root,p.host,''::text
 FROM links l JOIN v2_dispatch_investigation_group p ON p.id=l.parent_id
 WHERE NOT p.id=ANY(l.seen) AND depth<63
 ) SELECT DISTINCT id,parent_id,root_id,created_at,lifecycle_role,name,host,origin,route_scope,depth=0,active,source_root,usual,temporary FROM links ORDER BY root_id,created_at,id LIMIT 300`, uid)
	if err != nil {
		return nil, err
	}
	nodes := []AddressPathGroup{}
	families := map[int64]bool{}
	for rows.Next() {
		var g AddressPathGroup
		if err := rows.Scan(&g.ID, &g.Parent, &g.Root, &g.At, &g.Role, &g.Name, &g.Host, &g.Origin, &g.Scope, &g.Current, &g.Active, &g.SourceRoot, &g.Usual, &g.Temporary); err != nil {
			rows.Close()
			return nil, err
		}
		nodes = append(nodes, g)
		if g.SourceRoot > 0 {
			families[g.SourceRoot] = true
		}
		if g.Root > 0 {
			families[g.Root] = true
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	events := []AddressPathEvent{}
	if len(families) > 0 {
		roots := []int64{}
		for k := range families {
			roots = append(roots, k)
		}
		sqlText, args := buildInt64InQuery("SELECT id,root_id,group_id,kind,created_at FROM v2_dispatch_investigation_event WHERE root_id IN (%s) ORDER BY created_at DESC,id DESC LIMIT 40", roots)
		e, err := tx.QueryContext(ctx, sqlText, args...)
		if err != nil {
			return nil, err
		}
		defer e.Close()
		for e.Next() {
			var v AddressPathEvent
			if err := e.Scan(&v.ID, &v.Root, &v.Group, &v.Kind, &v.At); err != nil {
				return nil, err
			}
			events = append(events, v)
		}
		if err = e.Err(); err != nil {
			return nil, err
		}
	}
	history, err := tx.QueryContext(ctx, `SELECT id,root_id,origin_host,prior_group,next_group,prior_host,next_host,kind,at
 FROM v2_entry_timeline WHERE user_id=$1 ORDER BY id DESC LIMIT 100`, uid)
	if err != nil {
		return nil, err
	}
	defer history.Close()
	var changes []AddressTimeline
	for history.Next() {
		var r AddressTimeline
		if err = history.Scan(&r.ID, &r.Root, &r.Origin, &r.FromGroup, &r.ToGroup, &r.From, &r.To, &r.Kind, &r.At); err != nil {
			return nil, err
		}
		changes = append(changes, r)
	}
	return map[string]any{"Groups": nodes, "Events": events, "Changes": changes}, history.Err()
}
