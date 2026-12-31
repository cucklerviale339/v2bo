package admin

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Admission used to put a new cohort on a spare whenever the receiving root
// was inactive. A later admission to an actual fault child is not proof of
// its origin. Require the creation event and account for every current link.
type registrationObservation struct {
	id, root     int64
	host, origin string
	users        []int64
}

func registrationObservations(ctx context.Context, tx *sql.Tx, origins []string) ([]registrationObservation, error) {
	var groups []registrationObservation
	err := scanRouteRows(ctx, tx, `SELECT g.id,g.root_id,g.host,min(m.origin_host),jsonb_agg(m.user_id ORDER BY m.user_id)
 FROM v2_dispatch_investigation_group g JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
 JOIN LATERAL (SELECT e.kind,e.created_at,e.payload->>'host' AS host FROM v2_dispatch_investigation_event e
   WHERE e.group_id=g.id AND e.root_id=g.root_id ORDER BY e.id LIMIT 1) birth ON true
 WHERE g.active AND g.id<>g.root_id AND g.parent_id=g.root_id AND g.kind='observation'
 AND g.route_scope='business' AND g.lifecycle_role='ordinary' AND g.policy='smart'
 AND NOT g.manual_only AND NOT g.roster_frozen AND NOT g.observation_repair_pending
 AND g.temporary_host='' AND g.ordinary_address_group_id=0 AND g.no_pull_count=0
 AND birth.kind='members_admitted' AND birth.host=g.host AND birth.created_at BETWEEN g.created_at AND g.created_at+$2
 AND NOT EXISTS(SELECT FROM v2_entry_maintenance h WHERE h.group_id IN(g.id,g.root_id) OR h.host=g.host)
 AND NOT EXISTS(SELECT FROM v2_entry_change c WHERE c.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_event e WHERE e.group_id=g.id AND
   (e.first_failure_at<>0 OR e.kind NOT IN ('members_admitted','observation_imported')))
 AND NOT EXISTS(SELECT FROM v2_dispatch_investigation_event e WHERE e.root_id=g.root_id AND
   e.payload->'partitions' @> jsonb_build_array(jsonb_build_object('group_id',g.id)))
 GROUP BY g.id
 HAVING count(DISTINCT m.origin_host)=1 AND bool_and(m.root_id=g.root_id AND m.origin_host=ANY($1::text[]) AND m.origin_host<>g.host)
 AND bool_and(NOT EXISTS(SELECT FROM v2_entry_scope_member b WHERE b.user_id=m.user_id AND b.link_id=m.link_id))
 AND bool_and(EXISTS(SELECT FROM v2_dispatch_investigation_event e WHERE e.group_id=g.id AND e.kind='members_admitted'
   AND e.payload->>'host'=g.host AND e.payload->'user_ids' @> to_jsonb(m.user_id)))
 ORDER BY g.id`, func(row *sql.Rows) error {
		var g registrationObservation
		var raw []byte
		if err := row.Scan(&g.id, &g.root, &g.host, &g.origin, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &g.users); err != nil {
			return err
		}
		groups = append(groups, g)
		return nil
	}, origins, int64(investigationActionBudget.Seconds()))
	return groups, err
}

func retireRegistrationObservation(ctx context.Context, tx *sql.Tx, g registrationObservation) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM v2_dispatch_investigation_member WHERE group_id=$1`, g.id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET active=false,revision=revision+1,
 reason='取消新增用户独立观察，恢复节点条件直发' WHERE id=$1`, g.id); err != nil {
		return err
	}
	if err := investigationAudit(ctx, tx, g.root, g.id, "registration_restored", 0, map[string]any{
		"host": g.host, "origin": g.origin, "user_ids": g.users, "reason": "取消新增用户独立观察，恢复节点条件直发",
	}); err != nil {
		return err
	}
	return coolEntry(ctx, tx, g.host)
}
