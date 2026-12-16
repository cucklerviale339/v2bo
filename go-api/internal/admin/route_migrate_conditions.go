package admin

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	u "forest/go-api/internal/user"
)

// A migrated scope is never fed back to the original roster importer. Only
// unmapped accounts still served by a verified, retained rule are eligible
// for the optional one-time direct conversion. Missing migration evidence,
// a removed explicit link or edited retained rules invalidate that proof.
func verifiedRetainedScopes(ctx context.Context, tx *sql.Tx, bound map[int64]bool, links legacyTransfers) error {
	return scanRouteRows(ctx, tx, `SELECT s.address_id,
  COALESCE((s.evidence->>'Bound')::bigint,-1)=(SELECT count(*) FROM v2_entry_scope_member a WHERE a.address_id=s.address_id)
  AND coalesce((s.evidence->>'Bound')::bigint,0)>0
  AND NOT EXISTS(SELECT FROM v2_node_address_rule r WHERE r.group_id=s.address_id AND r.enabled=1 AND r.archived_at=0
    AND NOT EXISTS(SELECT FROM jsonb_array_elements(s.retained_rules) j WHERE j->>'id'=r.id::text AND to_jsonb(r) @> j))
  AND NOT EXISTS(SELECT FROM jsonb_array_elements(s.retained_rules) j
    WHERE (j->>'enabled')::int=1 AND coalesce((j->>'archived_at')::bigint,0)=0
    AND NOT EXISTS(SELECT FROM v2_node_address_rule r WHERE r.group_id=s.address_id AND j->>'id'=r.id::text AND to_jsonb(r) @> j))
 FROM v2_entry_scope s JOIN v2_node_address_group g ON g.id=s.address_id AND g.enabled=1 AND g.fixed_host=''
 WHERE EXISTS(SELECT FROM v2_node_address_rule r WHERE r.group_id=s.address_id AND r.enabled=1 AND r.archived_at=0)
 ORDER BY s.address_id`, func(row *sql.Rows) error {
		var sid int64
		var verified bool
		if err := row.Scan(&sid, &verified); err != nil {
			return err
		}
		if !bound[sid] {
			return nil
		}
		if !verified {
			return fmt.Errorf("范围 #%d 的原直发规则或已迁入名单与保留记录不一致，无法核定直发去向", sid)
		}
		links[sid] = nil
		return nil
	})
}

// Preserve only a reachable branch of the node's own expression with an
// active matching roster and no higher-priority explicit or direct result.
// The serving path never consults this history, a rule or the migration map.
// A different client can still use another branch without a group override.
func retainConditionalMemberships(ctx context.Context, tx *sql.Tx, st RouteState, nodes map[string]*RouteNode, scopes legacyTransfers, r *RouteMigrationReport) error {
	type member struct {
		User  int64  `json:"uid"`
		Group int64  `json:"gid"`
		Hosts string `json:"hosts"`
	}
	for _, sid := range sortedRouteKeys(scopes) {
		expressions := map[string]bool{}
		for _, n := range nodes {
			if n.Address == sid && n.Visible && !n.Independent && strings.Contains(n.Host, "(") {
				expressions[n.Host] = true
			}
		}
		if len(expressions) == 0 {
			continue
		}
		type candidate struct {
			group int64
			hosts map[string]bool
		}
		eligible := map[int64]candidate{}
		var prior int64
		var possible map[string]bool
		err := scanRouteRows(ctx, tx, `SELECT o.user_id,o.group_id,o.origin_host,COALESCE(a.plan_id,0),COALESCE(a.created_at,0)
   FROM v2_entry_origin_map o JOIN v2_user a ON a.id=o.user_id
   JOIN v2_dispatch_investigation_group g ON g.id=o.group_id AND g.active AND g.route_scope='business' AND g.address_id=o.address_id
   WHERE o.address_id=$1 AND o.reason='history' AND NOT EXISTS(
    SELECT FROM v2_entry_assignment m WHERE m.address_id=$1 AND m.user_id=o.user_id)
   ORDER BY o.user_id,o.group_id,o.origin_host`, func(row *sql.Rows) error {
			var uid, gid, plan, created int64
			var host string
			if e := row.Scan(&uid, &gid, &host, &plan, &created); e != nil {
				return e
			}
			if uid != prior {
				prior = uid
				possible = map[string]bool{}
				for expression := range expressions {
					for _, h := range u.PossibleRouteDefaultHostsAt(expression, uid, plan, created, st.At) {
						possible[h] = true
					}
				}
			}
			if !possible[host] || !addrutil.IsIPOrHostname(host) {
				return nil
			}
			a := eligible[uid]
			if a.group != 0 && a.group != gid {
				return fmt.Errorf("范围 #%d 内用户 %d 的不同节点条件对应多个组，请先明确唯一归属", sid, uid)
			}
			if a.group == 0 {
				a = candidate{group: gid, hosts: map[string]bool{}}
				eligible[uid] = a
			}
			a.hosts[host] = true
			return nil
		}, sid)
		if err != nil {
			return err
		}
		if len(eligible) == 0 {
			continue
		}
		list := make([]member, 0, len(eligible))
		for _, id := range sortedRouteKeys(eligible) {
			c := eligible[id]
			list = append(list, member{id, c.group, strings.Join(sortedRouteKeys(c.hosts), ",")})
		}
		result, err := tx.ExecContext(ctx, `WITH assigned AS (
   INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source,default_hosts)
   SELECT $1,x.uid,x.gid,$2,'condition',x.hosts FROM jsonb_to_recordset($3::jsonb) x(uid bigint,gid bigint,hosts text)
   RETURNING address_id,user_id,group_id,default_hosts
  ) UPDATE v2_entry_origin_map o SET reason='condition' FROM assigned a
    WHERE o.address_id=a.address_id AND o.user_id=a.user_id AND o.group_id=a.group_id AND o.reason='history'
    AND o.origin_host=ANY(string_to_array(a.default_hosts,','))`, sid, st.At, entryJSON(list))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || int(n) < len(list) {
			return fmt.Errorf("范围 #%d 的条件归属记录不完整", sid)
		}
		r.directProofs = append(r.directProofs, entryDigest([]any{"condition", sid, list}))
		r.Assignments += len(list)
		r.ConditionMembers += len(list)
	}
	return nil
}
