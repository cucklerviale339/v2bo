package admin

import (
	"context"
	"database/sql"
	"fmt"

	"forest/go-api/internal/platform/addrutil"
	u "forest/go-api/internal/user"
)

// Preserve a legacy multiplier range whose rule supplied the final address
// directly, with no investigation membership. This is an explicit, one-time
// conversion. A new user never inherits a retired numeric range, and neither
// a V7 release nor an existing scoped assignment is overwritten.
func retainDirectWinners(ctx context.Context, tx *sql.Tx, st RouteState, links legacyTransfers, r *RouteMigrationReport) error {
	r.created = map[int64]int64{}
	for _, sid := range sortedRouteKeys(links) {
		cfg, err := listAddressConfig(ctx, tx, &sid)
		if err != nil {
			return err
		}
		if len(cfg) != 1 || cfg[0].Enabled != 1 || cfg[0].FixedHost != "" {
			return fmt.Errorf("原直发范围 #%d 的配置已改变", sid)
		}
		winners := u.NewAddressLayout(activeRules(cfg[0]))
		byRule := map[int64][]int64{}
		hosts := map[int64]string{}
		query := `SELECT u.id FROM v2_user u WHERE NOT EXISTS(
    SELECT FROM v2_entry_assignment a WHERE a.address_id=$1 AND a.user_id=u.id) ORDER BY u.id`
		if r.AdoptRoles {
			query = `SELECT a.user_id FROM route_adoption a JOIN v2_entry_assignment m USING(address_id,user_id)
    WHERE a.address_id=$1 AND a.original_group IS NULL AND m.group_id IS NULL AND m.source='feedback_restore'
    ORDER BY a.user_id`
		}
		err = scanRouteRows(ctx, tx, query, func(row *sql.Rows) error {
			var uid int64
			if err := row.Scan(&uid); err != nil {
				return err
			}
			rule := winners.Winner(uid)
			if rule.ID == 0 {
				return nil
			}
			host := u.NormalizeDispatchHost(rule.Host)
			if !addrutil.IsIPOrHostname(host) || len(rule.ExtraNodes) != 0 {
				return fmt.Errorf("范围 #%d 的原直发规则 #%d 无法安全转为固定组", sid, rule.ID)
			}
			byRule[rule.ID] = append(byRule[rule.ID], uid)
			hosts[rule.ID] = host
			return nil
		}, sid)
		if err != nil {
			return err
		}
		for _, rule := range sortedRouteKeys(byRule) {
			users, host := byRule[rule], hosts[rule]
			var gid int64
			// The monitor index is resolved by host. Older databases may never have
			// initialized dispatch monitors, so don't require that optional table.
			err = tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group
    (root_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,route_scope,lifecycle_role,policy,roster_frozen,address_id,reason)
    VALUES(0,$1,'observation',$2,0,true,$3,$3,'business','ordinary','fixed',true,$4,'保留原直发名单，后续由本范围人工维护') RETURNING id`,
				fmt.Sprintf("原直发 #%d", rule), host, st.At, sid).Scan(&gid)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, gid); err != nil {
				return err
			}
			assignment := `INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
    SELECT $1,uid,$2,$3,'direct_rule' FROM unnest($4::bigint[]) x(uid)`
			if r.AdoptRoles {
				assignment = `UPDATE v2_entry_assignment SET group_id=$2,updated_at=$3,source='direct_rule'
     WHERE address_id=$1 AND user_id=ANY($4::bigint[]) AND group_id IS NULL AND source='feedback_restore'`
			}
			result, err := tx.ExecContext(ctx, `WITH converted AS (`+assignment+`
    RETURNING address_id,user_id,group_id
   ) INSERT INTO v2_entry_origin_map(address_id,user_id,original_group,original_root,origin_host,group_id,reason)
    SELECT address_id,user_id,0,0,$5,group_id,'direct_rule' FROM converted`, sid, gid, st.At, users, host)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || int(n) != len(users) {
				return fmt.Errorf("范围 #%d 的原直发规则 #%d 人数不符，已停止", sid, rule)
			}
			r.created[gid] = rule
			r.directProofs = append(r.directProofs, entryDigest([]any{rule, sid, host, users}))
			r.DirectGroups++
			r.Groups++
			r.DirectMembers += len(users)
			r.Origins += len(users)
			r.Assignments += len(users)
		}
	}
	if len(r.created) > 0 {
		_, err := tx.ExecContext(ctx, `UPDATE v2_entry_route_backup SET baseline=jsonb_set(baseline,'{direct_groups}',$1::jsonb) WHERE epoch=$2`, entryJSON(r.created), r.Epoch)
		return err
	}
	return nil
}

// The sequence advances on rolled-back previews. Only newly generated IDs
// are normalized to the original rule number in the comparison, never the
// host, scope, membership set, role or the identity of an existing group.
func (r *RouteMigrationReport) normalizeProposedGroups(lines []u.RouteDecision) {
	if len(r.created) == 0 {
		return
	}
	for i := range lines {
		if rule := r.created[lines[i].Group]; rule != 0 {
			lines[i].Group = 0
			lines[i].Rule = rule
		}
	}
}

func (r *RouteMigrationReport) publishDirectGroups() {
	if len(r.created) == 0 {
		return
	}
	byRule := map[int64]int64{}
	for id, rule := range r.created {
		byRule[rule] = id
	}
	for i, g := range r.ScopeGroups {
		if id := byRule[g.Rule]; id != 0 {
			r.ScopeGroups[i].Group = id
		}
	}
}
