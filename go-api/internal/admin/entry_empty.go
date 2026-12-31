package admin

import (
	"context"
	"database/sql"
	"fmt"
)

// Full relations, including deleted accounts, determine emptiness. The board
// and both command phases use this check. The caller holds the dispatch and
// address locks for apply, and verifies the complete routing projection after
// the delete. Remove only the empty group, preserving evidence, DNS and monitors.
func emptyEntryReview(ctx context.Context, tx *sql.Tx, st entryState, only int64) (map[int64]string, error) {
	return entryDeletionReview(ctx, tx, st, only, false)
}

// An explicit zero-delivery deletion may dissolve an old roster. It must
// never depend on the currently selected address, the visibility filters,
// or on whether the server has seen a recent subscription request.
func entryDeletionReview(ctx context.Context, tx *sql.Tx, st entryState, only int64, unused bool) (map[int64]string, error) {
	candidates := map[int64]string{}
	for id := range st.Groups {
		if only == 0 || only == id {
			candidates[id] = ""
		}
	}
	if !unused {
		for _, m := range st.Relations {
			delete(candidates, m.Group)
		}
	}
	for _, r := range st.Routes {
		delete(candidates, r.Group)
	}
	if len(candidates) == 0 {
		return candidates, nil
	}
	ids := make([]int64, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	var references map[string][]string
	if !unused {
		refs, err := legacyDispatchReferences(ctx, tx, true)
		if err != nil {
			return nil, err
		}
		references = refs
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.id,CASE
 WHEN g.address_id<>0 OR EXISTS(SELECT FROM v2_entry_routing WHERE enabled) THEN '该组由节点范围分配管理'
 WHEN g.temporary_host<>'' OR g.temporary_monitor_id<>0 OR EXISTS(SELECT FROM v2_entry_maintenance h
   WHERE h.group_id=g.id OR h.original->'Destinations' @> jsonb_build_array(jsonb_build_object('ID',g.id)))
   THEN '仍有维护或回切任务'
 WHEN g.kind='confirmed' OR COALESCE(g.confirmation_proof,'{}'::jsonb) NOT IN ('{}'::jsonb,'null'::jsonb)
   OR (g.observation_repair_pending AND (NOT $2::boolean OR EXISTS(
     SELECT FROM v2_dispatch_monitor m JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id
     WHERE m.id=g.monitor_id AND m.enabled AND NOT m.deleted))) OR EXISTS(SELECT FROM v2_dispatch_investigation_confirmation WHERE group_id=g.id)
   THEN '仍有确认或补发任务'
 WHEN g.lifecycle_role<>'ordinary' OR g.ordinary_address_group_id<>0 OR g.ordinary_host<>'' OR g.legacy_root_id<>0
   OR EXISTS(SELECT FROM v2_entry_scope_policy WHERE receive_group=g.id)
   THEN '仍是晋级、分配或接收目标'
 WHEN $2 AND (g.route_scope NOT IN ('global','business') OR g.root_id<=0) THEN '缺少有效的分组来源'
 WHEN NOT $2 AND g.route_scope='business' AND (g.root_id=g.id OR g.root_id<=0) THEN '原始业务组可能继续接收成员'
 WHEN g.route_scope='global' AND NOT (g.manual_only AND g.roster_frozen AND g.policy='fixed')
   THEN '全站分配仍有自动处理策略'
 WHEN EXISTS(SELECT FROM v2_dispatch_investigation_group child WHERE child.id<>g.id AND g.id IN(child.parent_id,child.root_id))
   OR (NOT $2 AND (EXISTS(SELECT FROM v2_dispatch_investigation_member m WHERE m.root_id=g.id OR m.origin_host=g.host)
   OR EXISTS(SELECT FROM v2_entry_exit x WHERE x.root_id=g.id OR x.origin_host=g.host)))
   THEN '仍有下级分组或来源关系'
 WHEN EXISTS(SELECT FROM v2_entry_incident e WHERE e.closed_at=0 AND (
   e.group_id=g.id OR e.snapshot->'Destinations' @> jsonb_build_array(jsonb_build_object('ID',g.id))
   OR e.snapshot->'After' @> jsonb_build_array(jsonb_build_object('Group',g.id))))
   OR EXISTS(SELECT FROM v2_dispatch_investigation_incident WHERE group_id=g.id AND generation=g.generation)
   OR EXISTS(SELECT FROM v2_entry_expected WHERE route->>'Group'=g.id::text)
   OR EXISTS(SELECT FROM v2_dispatch_risk_history_issue WHERE group_id=g.id OR root_id=g.id)
   OR EXISTS(SELECT FROM v2_dispatch_risk_member WHERE group_id=g.id AND cleared_at=0)
   THEN '仍有待核对的故障、下发或筛选记录'
 WHEN EXISTS(SELECT FROM v2_entry_assignment WHERE group_id=g.id)
   OR EXISTS(SELECT FROM v2_entry_feedback_member WHERE group_id=g.id)
   OR EXISTS(SELECT FROM v2_entry_origin_map WHERE group_id=g.id OR original_group=g.id OR original_root=g.id)
   OR EXISTS(SELECT FROM v2_entry_change_member WHERE g.id IN(previous_group,following_group) AND restored_by=0)
   THEN '仍有成员归属或恢复依赖'
 WHEN EXISTS(SELECT FROM v2_dispatch_auto_split_group WHERE monitor_id=g.monitor_id OR host=g.host)
   OR EXISTS(SELECT FROM v2_dispatch_auto_split_operation WHERE monitor_id=g.monitor_id AND status='waiting')
   OR (NOT $2 AND EXISTS(SELECT FROM v2_node_address_group WHERE fixed_host<>'' AND lower(rtrim(fixed_host,'.'))=lower(rtrim(g.host,'.'))))
   THEN '仍有关联的自动细分或地址组'
 ELSE '' END
 FROM v2_dispatch_investigation_group g WHERE g.active AND g.id=ANY($1::bigint[])`, ids, unused)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	checked := map[int64]string{}
	for rows.Next() {
		var id int64
		var reason string
		if err = rows.Scan(&id, &reason); err != nil {
			return nil, err
		}
		if reason == "" && !unused {
			refs := references[routeHealthHost(st.Groups[id].Host)]
			if len(refs) != 1 || refs[0] != fmt.Sprintf("谁是卧底 #%d", id) {
				reason = "入口仍被其他分配、节点或回退配置引用"
			}
		}
		checked[id] = reason
	}
	return checked, rows.Err()
}

func planEmptyEntry(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	c, g := p.cmd, p.group
	if c.Event != 0 || c.Address != 0 || c.Root != 0 || c.Pool != 0 || c.Partial || c.Hours != 0 || c.Chain || c.Rebind {
		return p.block("删除空组不能同时更改其他配置")
	}
	if g.ID == 0 || !g.Active {
		return p.block("分配已停用或已删除")
	}
	if err := requireLegacyDispatch(ctx, tx); err != nil {
		return err
	}
	status, err := emptyEntryReview(ctx, tx, p.state, g.ID)
	if err != nil {
		return err
	}
	reason, ok := status[g.ID]
	if !ok {
		return p.block("仍有成员关系或下发记录，不能删除")
	}
	if reason != "" {
		return p.block(reason)
	}
	p.From = g.Host
	return nil
}

func deleteEmptyEntry(ctx context.Context, tx *sql.Tx, p *entryPlan) error {
	r, err := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_investigation_group g
 WHERE g.id=$1 AND g.revision=$2 AND g.active AND g.address_id=0
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_member WHERE group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_dispatch_global_member WHERE group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_entry_maintenance WHERE group_id=g.id)`, p.group.ID, p.group.Revision)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return splitEditInvalid("分配状态已变化，未删除，请重新核对")
	}
	return nil
}
