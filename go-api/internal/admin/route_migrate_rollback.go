package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	u "forest/go-api/internal/user"
)

// A site switchback is permitted only before the first new write. Otherwise
// use event-level recovery or prepare an explicit reconciliation. Never copy
// a full database over unrelated registrations, payments or newer user data.
func reverseMigration(ctx context.Context, tx *sql.Tx, c RouteMigration, st RouteState) (RouteMigrationReport, error) {
	r := RouteMigrationReport{Rollback: true, Epoch: st.Epoch, Snapshot: st.Snapshot}
	if !st.Enabled {
		return r, errors.New("分组下发未启用，不能回退")
	}
	var unchanged bool
	var previousHash string
	err := tx.QueryRowContext(ctx, `SELECT (b.baseline->>'revision')::bigint=r.revision AND NOT r.auto_enabled
 AND NOT EXISTS(SELECT FROM v2_entry_change WHERE routing_epoch=r.epoch)
 AND NOT EXISTS(SELECT FROM jsonb_to_recordset(b.baseline->'groups') AS x(id bigint, revision bigint, generation bigint, host text,ordinary_host text)
 LEFT JOIN v2_dispatch_investigation_group g ON x.id=g.id WHERE g.id IS NULL OR NOT g.active OR g.revision<>x.revision OR g.generation<>x.generation OR g.host<>coalesce(b.baseline->'stage_hosts'->>x.id::text,x.host))
 AND NOT EXISTS(SELECT FROM v2_entry_assignment a WHERE a.source NOT IN ('explicit','legacy_rule','global','direct_rule','condition'))
 AND NOT EXISTS(SELECT FROM v2_entry_scope_policy WHERE enabled OR receive_group<>0),
 r.report->>'revision',jsonb_array_length(b.baseline->'groups'),(SELECT count(*) FROM v2_entry_assignment)
 FROM v2_entry_routing r JOIN v2_entry_route_backup b ON b.epoch=r.epoch WHERE r.id=1`).Scan(&unchanged, &previousHash, &r.Groups, &r.Assignments)
	if err != nil {
		return r, fmt.Errorf("回退基线缺失或不可读: %w", err)
	}
	if !unchanged {
		return r, errors.New("切换后已有新变更，禁止整体回退，请按变更记录逐项恢复")
	}
	// Recompute both sides in this transaction. Accounts, client conditions
	// and plan eligibility can change without an administrative command.
	baseline, err := previewMigrationHash(ctx, tx)
	if err != nil {
		return r, err
	}
	nodes, err := routeNodes(ctx, tx)
	if err != nil {
		return r, err
	}
	current, err := u.NewRouteAudit(ctx, tx, st.At, false)
	if err != nil {
		return r, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM v2_entry_assignment; DELETE FROM v2_entry_feedback_member; DELETE FROM v2_entry_scope_policy; DELETE FROM v2_entry_restriction;
 DELETE FROM v2_entry_origin_map; DELETE FROM v2_entry_auto_checkpoint;
 SET LOCAL forest.route_delete_empty='on';
 DELETE FROM v2_dispatch_investigation_group g USING v2_entry_route_backup b,v2_entry_routing r
 WHERE b.epoch=r.epoch AND r.id=1 AND (b.baseline->'direct_groups') ? g.id::text;
 UPDATE v2_insider_rule i SET exclude_independent=x.excluded FROM v2_entry_route_backup b
 JOIN v2_entry_routing r ON b.epoch=r.epoch
 CROSS JOIN LATERAL jsonb_to_recordset(b.baseline->'independent') AS x(id bigint,excluded boolean)
 WHERE i.id=x.id AND i.exclude_independent IS DISTINCT FROM x.excluded;
 UPDATE v2_dispatch_investigation_group g SET address_id=x.address,route_scope=x.scope,
  host=x.host,monitor_id=COALESCE(x.monitor,g.monitor_id),ordinary_host=coalesce(x.ordinary_host,''),
  ordinary_address_group_id=coalesce(x.ordinary_scope,0)
 FROM v2_entry_route_backup b JOIN v2_entry_routing r ON b.epoch=r.epoch
 CROSS JOIN LATERAL jsonb_to_recordset(b.baseline->'groups') AS x(id bigint,address integer,scope text,host text,monitor bigint,ordinary_host text,ordinary_scope bigint) WHERE g.id=x.id;
 -- The normal trigger increments this value on selector changes. Restore the
 -- exact pre-switch selector revision only after its host/scope are restored.
 UPDATE v2_dispatch_investigation_group g SET ordinary_entry_revision=x.ordinary_revision
 FROM v2_entry_route_backup b JOIN v2_entry_routing r ON b.epoch=r.epoch
 CROSS JOIN LATERAL jsonb_to_recordset(b.baseline->'groups') AS x(id bigint,ordinary_revision bigint)
 WHERE g.id=x.id AND x.ordinary_revision IS NOT NULL AND g.ordinary_entry_revision<>x.ordinary_revision;
 UPDATE v2_entry_routing r SET
  promotion_paused=COALESCE((b.baseline->'routing'->>'promotion_paused')::boolean,false),
  promotion_observation_only=COALESCE((b.baseline->'routing'->>'promotion_observation_only')::boolean,false)
 FROM v2_entry_route_backup b WHERE b.epoch=r.epoch AND r.id=1;
 UPDATE v2_entry_routing SET enabled=false,auto_enabled=false,roles_adopted=false,epoch=epoch+1,revision=revision+1,switched_at=0,
  report=jsonb_build_object('rollback_of',epoch,'previous',report->>'revision') WHERE id=1;
 SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return r, err
	}
	legacy, err := u.NewRouteAudit(ctx, tx, st.At, true)
	if err != nil {
		return r, err
	}
	outcomes, err := auditRouteSwitch(ctx, tx, st, nodes, current, legacy, &r)
	if err != nil {
		return r, err
	}
	r.Revision = entryDigest([]any{"rollback", previousHash, baseline, st.Epoch, st.Revision, st.NodeVersion, st.GlobalVersion, nodes, r, outcomes})
	if c.Confirm == "" {
		return r, nil
	}
	if c.Confirm != r.Revision {
		return r, errors.New("当前订阅、回退目的或基线已改变，请重新核对")
	}
	if r.changesVisibility() {
		return r, errors.New("回退将改变可见节点，已拒绝切换，请先核实订阅权限")
	}
	if err = tx.Commit(); err != nil {
		return r, err
	}
	r.Applied = true
	return r, nil
}
