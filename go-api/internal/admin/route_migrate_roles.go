package admin

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	u "forest/go-api/internal/user"
)

// The legacy selector has already been captured in RouteAudit. Do this only
// after resolving original membership evidence, while the original special
// scope and host are still intact during that selection.
func convertRouteRoles(ctx context.Context, tx *sql.Tx, st RouteState, r *RouteMigrationReport) error {
	if err := tx.QueryRowContext(ctx, `SELECT NOT lifecycle_enabled OR promotion_paused,promotion_observation_only
 FROM v2_dispatch_investigation_settings WHERE id=1`).Scan(&r.PromotionPaused, &r.PromotionObservationOnly); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_entry_routing SET promotion_paused=$1,promotion_observation_only=$2 WHERE id=1`, r.PromotionPaused, r.PromotionObservationOnly); err != nil {
		return err
	}
	if !r.AdoptRoles {
		// In the old resolver an insider match removed access to independent nodes.
		// This is an entitlement boundary carried by the rule, not a new identity
		// applied to individual accounts. A later edit can explicitly change it.
		if err := tx.QueryRowContext(ctx, `WITH guarded AS (UPDATE v2_insider_rule
  SET exclude_independent=true WHERE enabled=1 RETURNING id) SELECT count(*) FROM guarded`).Scan(&r.IndependentGuards); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `WITH imported AS (INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at)
 SELECT user_id,group_id,$1 FROM v2_entry_origin_map WHERE reason='feedback' RETURNING user_id) SELECT count(*) FROM imported`, st.At).Scan(&r.FeedbackMembers); err != nil {
			return err
		}
	} else {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_entry_feedback_member`).Scan(&r.FeedbackMembers); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM v2_insider_rule WHERE enabled=1 AND exclude_independent`).Scan(&r.IndependentGuards); err != nil {
			return err
		}
	}
	stageHosts := map[int64]string{}
	if err := scanRouteRows(ctx, tx, `WITH counts AS (
  SELECT group_id,count(*) AS n FROM v2_entry_assignment WHERE group_id IS NOT NULL GROUP BY group_id
  UNION ALL SELECT group_id,count(*) AS n FROM v2_entry_feedback_member GROUP BY group_id)
 SELECT g.id,g.address_id,g.lifecycle_role,g.roster_frozen,g.ordinary_host,COALESCE(c.n,0),`+routeFeedbackSQL+`
 FROM v2_dispatch_investigation_group g LEFT JOIN counts c ON c.group_id=g.id WHERE g.active ORDER BY g.id`, func(row *sql.Rows) error {
		var t RouteGroupTransfer
		var host string
		var feedback bool
		if err := row.Scan(&t.Group, &t.Address, &t.Role, &t.RosterFrozen, &host, &t.Users, &feedback); err != nil {
			return err
		}
		if feedback {
			t.Role = "feedback"
			r.FeedbackGroups++
		} else if t.Address == 0 {
			return fmt.Errorf("分组 #%d 缺少承接范围", t.Group)
		}
		if host != "" {
			stageHosts[t.Group] = u.NormalizeDispatchHost(host)
			t.StageEntry = true
			r.StageEntries++
		}
		if rule := r.created[t.Group]; rule != 0 {
			t.Group, t.Rule = 0, rule
		}
		r.ScopeGroups = append(r.ScopeGroups, t)
		return nil
	}); err != nil {
		return err
	}
	// The proposed IDs can advance between preview and confirmation. Sort
	// generated groups by the original rule ID, independent of the sequence.
	if len(r.created) > 0 {
		sort.Slice(r.ScopeGroups, func(i, j int) bool {
			a, b := r.ScopeGroups[i], r.ScopeGroups[j]
			if a.Rule == b.Rule {
				return a.Group < b.Group
			}
			return a.Rule < b.Rule
		})
	}
	if len(stageHosts) == 0 {
		return nil
	}
	if r.AdoptRoles {
		return fmt.Errorf("当前范围存在未处理的阶段入口，暂不能接续升级")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_entry_route_backup SET baseline=jsonb_set(baseline,'{stage_hosts}',$1::jsonb) WHERE epoch=$2`, entryJSON(stageHosts), r.Epoch); err != nil {
		return err
	}
	monitor := "0"
	var haveMonitors bool
	if err := tx.QueryRowContext(ctx, "SELECT to_regclass('v2_dispatch_monitor') IS NOT NULL").Scan(&haveMonitors); err != nil {
		return err
	}
	if haveMonitors {
		monitor = `coalesce((SELECT max(m.id) FROM v2_dispatch_monitor m WHERE NOT m.deleted AND m.host=s.value),0)`
	}
	// The endpoint was the actual ordinary destination of this stage, not a
	// blanket override. Clear its legacy selector so future group moves,
	// reservations and maintenance work against one canonical serving host.
	result, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group g
 SET host=s.value,monitor_id=`+monitor+`,ordinary_host='',ordinary_address_group_id=0
 FROM jsonb_each_text($1::jsonb) s WHERE g.id=s.key::bigint AND g.active AND g.route_scope='business'
 AND g.ordinary_address_group_id=g.address_id AND g.address_id>0
 AND g.lifecycle_role IN ('stable','whitelist') AND g.ordinary_host<>''`, entryJSON(stageHosts))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || int(n) != len(stageHosts) {
		return fmt.Errorf("阶段组与普通入口不匹配，已取消迁移")
	}
	return nil
}

// Compare the route waiting underneath the temporary feedback overlay as a
// distinct review. The original global roster exists unchanged on rollback.
func auditFeedbackRelease(ctx context.Context, tx *sql.Tx, ids map[int64]bool, old, next *u.RouteAudit, r *RouteMigrationReport) ([]string, error) {
	groups := map[int64]bool{}
	users := map[int64]bool{}
	if err := scanRouteRows(ctx, tx, `SELECT m.group_id,m.user_id FROM v2_dispatch_global_member m
 JOIN v2_dispatch_investigation_group g ON g.id=m.group_id WHERE g.active AND `+routeFeedbackSQL+`
 ORDER BY m.user_id`, func(row *sql.Rows) error {
		var group, uid int64
		if err := row.Scan(&group, &uid); err != nil {
			return err
		}
		if ids[uid] {
			groups[group] = true
			users[uid] = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	dest := &r.FeedbackRelease
	dest.Sources = map[string]int{}
	dest.Differences = []RouteDifference{}
	var outcomes []string
	remaining := sortedRouteKeys(users)
	for len(remaining) > 0 {
		batch := remaining[:min(len(remaining), 256)]
		remaining = remaining[len(batch):]
		before, err := old.BatchWithoutOverrides(ctx, batch, groups, nil)
		if err != nil {
			return nil, err
		}
		after, err := next.BatchWithoutOverrides(ctx, batch, groups, nil)
		if err != nil {
			return nil, err
		}
		r.normalizeProposedGroups(after)
		selected := map[int64]bool{}
		for _, uid := range batch {
			selected[uid] = true
		}
		detail, err := compareRouteMigration(before, after, selected)
		if err != nil {
			return nil, err
		}
		dest.merge(detail)
		outcomes = append(outcomes, routeOutcomeDigest(before), routeOutcomeDigest(after))
	}
	return outcomes, nil
}
