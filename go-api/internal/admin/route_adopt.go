package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	u "forest/go-api/internal/user"
)

// A site that already activated R3 must not replay its whole migration. That
// would discard real edits, releases and possibly reassign retired accounts.
// Repair only a provably untouched former global feedback roster, from its
// original winning assignments. Other global groups and insider entitlements
// are already live and are left alone.
func adoptRouteRoles(ctx context.Context, tx *sql.Tx, st RouteState, c RouteMigration) (RouteMigrationReport, error) {
	r := RouteMigrationReport{AdoptRoles: true, Epoch: st.Epoch, Snapshot: st.Snapshot}
	if !st.Enabled || st.AutoEnabled || c.Scope != 0 || len(c.GroupScopes) != 0 || c.Rollback || c.InferScopes || c.KeepConditions {
		return r, errors.New("接续升级仅用于已切换并暂停自动处理的站点，不能重新指定范围")
	}
	var available bool
	err := tx.QueryRowContext(ctx, `SELECT NOT r.roles_adopted AND EXISTS(
   SELECT FROM v2_entry_route_backup b WHERE b.epoch=r.epoch AND jsonb_typeof(b.baseline->'groups')='array')
   AND NOT EXISTS(SELECT FROM v2_entry_feedback_member)
   AND NOT EXISTS(SELECT FROM v2_entry_maintenance)
   AND NOT EXISTS(SELECT FROM v2_entry_incident WHERE closed_at=0)
   AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_group WHERE active AND address_id=0)
   FROM v2_entry_routing r WHERE r.id=1`).Scan(&available)
	if err != nil {
		return r, err
	}
	if !available {
		return r, errors.New("已完成接续升级，或缺少完整切换记录、仍有待复核事件")
	}
	baseline, err := previewMigrationHash(ctx, tx)
	if err != nil {
		return r, err
	}
	nodes, err := routeNodes(ctx, tx)
	if err != nil {
		return r, err
	}
	before, err := u.NewRouteAudit(ctx, tx, st.At, false)
	if err != nil {
		return r, err
	}
	var candidates []int64
	err = scanRouteRows(ctx, tx, `SELECT g.id,g.address_id>0 AND g.active AND g.revision=x.revision AND g.host=x.host
 AND g.generation=x.generation AND g.temporary_host='' AND g.ordinary_host='' AND g.route_scope='business'
 AND NOT EXISTS(SELECT FROM v2_entry_scope_policy p WHERE p.receive_group=g.id)
 FROM v2_entry_route_backup b
 CROSS JOIN LATERAL jsonb_to_recordset(b.baseline->'groups') x(id bigint,scope text,host text,generation bigint,revision bigint)
 JOIN v2_dispatch_investigation_group g ON g.id=x.id
 WHERE b.epoch=$1 AND x.scope='global' AND g.active AND g.policy='fixed' AND g.manual_only AND g.roster_frozen
 AND g.kind<>'confirmed' AND g.lifecycle_role='ordinary' ORDER BY g.id`, func(row *sql.Rows) error {
		var id int64
		var ok bool
		if err := row.Scan(&id, &ok); err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("原全站组 #%d 切换后已调整，请核对名单与入口后单独处理", id)
		}
		candidates = append(candidates, id)
		return nil
	}, st.Epoch)
	if err != nil {
		return r, err
	}
	// Verify both directions, including empty rosters. A release, move or
	// reassignment after the old cutover must never silently be resurrected.
	if _, err = tx.ExecContext(ctx, `CREATE TEMP TABLE route_adoption ON COMMIT DROP AS
  SELECT a.address_id,a.user_id,a.group_id,a.version,a.source,
   (SELECT count(*) FROM v2_entry_origin_map o WHERE o.address_id=a.address_id
    AND o.user_id=a.user_id AND o.reason IN ('explicit','legacy_rule')) AS proofs,
   (SELECT min(o.group_id) FROM v2_entry_origin_map o WHERE o.address_id=a.address_id AND o.user_id=a.user_id
    AND o.reason IN ('explicit','legacy_rule')) AS original_group
  FROM v2_entry_assignment a WHERE a.group_id=ANY($1::bigint[])`, candidates); err != nil {
		return r, err
	}
	var invalid int
	var evidence string
	err = tx.QueryRowContext(ctx, `WITH expected AS (
    SELECT w.user_id,w.group_id FROM v2_dispatch_global_member w JOIN v2_user account ON account.id=w.user_id
    WHERE w.group_id=ANY($1::bigint[])
     AND NOT EXISTS(SELECT FROM v2_entry_retired_account d WHERE d.user_id=w.user_id AND d.epoch=$2)
   ), checked AS (
    SELECT a.*,e.user_id IS NOT NULL AND a.user_id IS NOT NULL
     AND a.source='global' AND a.proofs<=1
     AND EXISTS(SELECT FROM v2_entry_origin_map m WHERE m.group_id=a.group_id AND m.address_id=a.address_id
      AND m.user_id=a.user_id AND m.reason='global')
     AND (a.original_group IS NULL OR EXISTS(SELECT FROM v2_dispatch_investigation_group g
       JOIN v2_node_address_group s ON s.id=g.address_id AND s.enabled=1
       WHERE g.id=a.original_group AND g.address_id=a.address_id AND g.active
       AND g.host<>'' AND g.temporary_host='' AND g.route_scope='business' AND NOT g.id=ANY($1::bigint[]))) AS ok
    FROM route_adoption a FULL JOIN expected e ON e.user_id=a.user_id AND e.group_id=a.group_id
   ) SELECT count(*) FILTER(WHERE ok IS NOT TRUE),count(*) FILTER(WHERE original_group IS NOT NULL),
     encode(sha256(convert_to(coalesce(jsonb_agg(to_jsonb(c) ORDER BY c.user_id)::text,'[]'),'UTF8')),'hex')
   FROM checked c`, candidates, st.Epoch).Scan(&invalid, &r.RestoredScopes, &evidence)
	if err != nil {
		return r, err
	}
	if invalid != 0 {
		return r, fmt.Errorf("有 %d 条手动反馈名单或原分配已变化、失效或来源不唯一，未接续升级", invalid)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_route_backup SET baseline=baseline||jsonb_build_object(
    'before_roles',(SELECT report FROM v2_entry_routing WHERE id=1),
    'feedback_assignments',coalesce((SELECT jsonb_agg(to_jsonb(a) ORDER BY user_id) FROM route_adoption a),'[]'::jsonb))
   WHERE epoch=$1`, st.Epoch); err != nil {
		return r, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_assignment t SET group_id=a.original_group,source='feedback_restore',updated_at=$1
   FROM route_adoption a WHERE t.address_id=a.address_id AND t.user_id=a.user_id AND t.version=a.version`, st.At); err != nil {
		return r, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET route_scope='global',address_id=0,
   revision=revision+1 WHERE id=ANY($1::bigint[])`, candidates); err != nil {
		return r, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at)
    SELECT user_id,group_id,$1 FROM route_adoption`, st.At); err != nil {
		return r, err
	}
	if c.KeepDirect {
		bound := map[int64]bool{}
		for _, n := range nodes {
			if n.Address > 0 && !n.Independent {
				bound[n.Address] = true
			}
		}
		links := legacyTransfers{}
		if err = verifiedRetainedScopes(ctx, tx, bound, links); err != nil {
			return r, err
		}
		if err = retainDirectWinners(ctx, tx, st, links, &r); err != nil {
			return r, err
		}
	}
	if err = convertRouteRoles(ctx, tx, st, &r); err != nil {
		return r, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_assignment WHERE group_id IS NOT NULL`).Scan(&r.Assignments); err != nil {
		return r, err
	}
	r.Groups = len(r.ScopeGroups)
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_routing SET roles_adopted=true,revision=revision+1 WHERE id=1;
 SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return r, err
	}
	after, err := u.NewRouteAudit(ctx, tx, st.At, false)
	if err != nil {
		return r, err
	}
	outcomes, err := auditRouteSwitch(ctx, tx, st, nodes, before, after, &r)
	if err != nil {
		return r, err
	}
	r.Revision = entryDigest([]any{baseline, "adopt-roles", c.KeepDirect, r.directProofs, candidates, evidence, nodes, st.Revision, r, outcomes})
	if strings.TrimSpace(c.Confirm) == "" {
		return r, nil
	}
	if c.Confirm != r.Revision {
		return r, errors.New("原反馈名单、范围配置或下发结果已变化，请重新预览")
	}
	if r.changesVisibility() {
		return r, errors.New("接续升级存在可见范围变化，未应用")
	}
	r.publishDirectGroups()
	if err = reconcileMigratedPool(ctx, tx, st.At); err != nil {
		return r, err
	}
	r.Applied = true
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_routing SET report=$1::jsonb WHERE id=1`, entryJSON(r)); err != nil {
		r.Applied = false
		return r, err
	}
	if err = tx.Commit(); err != nil {
		r.Applied = false
		return r, err
	}
	return r, nil
}
