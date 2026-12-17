package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
)

// Scope is the explicit destination for old site-wide groups and groups
// without a binding. Explicit V7 scope links always keep their own scope.
// A group used by several scopes cannot be silently duplicated.
type RouteMigration struct {
	AdoptRoles     bool
	KeepDirect     bool
	KeepConditions bool
	InferScopes    bool
	Scope          int64
	GroupScopes    map[int64]int64
	Confirm        string
	Rollback       bool
}

type RouteGroupTransfer struct {
	Rule         int64  `json:"origin_rule,omitempty"`
	Group        int64  `json:"group"`
	Address      int64  `json:"address"`
	Role         string `json:"role"`
	Users        int    `json:"users"`
	RosterFrozen bool   `json:"roster_frozen"`
	StageEntry   bool   `json:"stage_entry"`
}
type RouteMigrationReport struct {
	created                  map[int64]int64
	directProofs             []string
	ConditionMembers         int                  `json:"condition_members,omitempty"`
	DirectGroups             int                  `json:"direct_groups,omitempty"`
	DirectMembers            int                  `json:"direct_members,omitempty"`
	AdoptRoles               bool                 `json:"adopt_roles,omitempty"`
	RestoredScopes           int                  `json:"restored_scopes,omitempty"`
	FeedbackGroups           int                  `json:"feedback_groups"`
	FeedbackMembers          int                  `json:"feedback_members"`
	StageEntries             int                  `json:"stage_entries"`
	IndependentGuards        int                  `json:"independent_guards"`
	PromotionPaused          bool                 `json:"promotion_paused"`
	PromotionObservationOnly bool                 `json:"promotion_observation_only"`
	ScopeGroups              []RouteGroupTransfer `json:"scope_groups,omitempty"`
	FeedbackRelease          RouteComparison      `json:"feedback_release"`
	Epoch                    int64                `json:"epoch"`
	Snapshot                 int64                `json:"snapshot"`
	Revision                 string               `json:"revision"`
	Applied                  bool                 `json:"applied"`
	Rollback                 bool                 `json:"rollback"`
	Groups                   int                  `json:"groups"`
	Assignments              int                  `json:"assignments"`
	Origins                  int                  `json:"origins"`
	LegacyLinks              int                  `json:"legacy_links,omitempty"`
	Restrictions             int                  `json:"restrictions"`
	OldGlobal                int                  `json:"old_global"`
	Overlap                  int                  `json:"overlap"`
	Ranges                   int                  `json:"retired_ranges"`
	DirectRules              int                  `json:"retired_rules"`
	Effective                RouteComparison      `json:"effective"`
	Underlying               RouteComparison      `json:"underlying"`
	Other                    RouteComparison      `json:"other"`
	EmptyClient              RouteComparison      `json:"empty_client"`
}

func previewMigrationHash(ctx context.Context, tx *sql.Tx) (string, error) {
	// Use a separate digest for the complete configuration. This includes
	// inactive and as-yet-unused rules and stale membership, not just today's
	// visible hosts. Only a single aggregate digest leaves the transaction.
	var baseline string
	err := tx.QueryRowContext(ctx, `SELECT encode(sha256(convert_to(jsonb_build_array(
  current_database(),current_schema(),
  (SELECT jsonb_build_array(lifecycle_enabled,promotion_paused,promotion_observation_only)
   FROM v2_dispatch_investigation_settings WHERE id=1),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM v2_dispatch_investigation_group t WHERE active),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM v2_node_address_group t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM v2_node_address_binding t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM v2_node_address_rule t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM v2_insider_rule t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY user_id) FROM v2_dispatch_global_member t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY link_id) FROM v2_dispatch_investigation_member t),
  (SELECT jsonb_agg(t.address_id ORDER BY t.address_id) FROM v2_entry_scope t),
  (SELECT jsonb_agg(to_jsonb(t) ORDER BY address_id,user_id) FROM v2_entry_scope_member t)
 )::text,'UTF8')),'hex')`).Scan(&baseline)
	return baseline, err
}
func migrateScopes(ctx context.Context, tx *sql.Tx, c RouteMigration, nodes map[string]*RouteNode, links legacyTransfers) (map[int64]int64, error) {
	enabled := map[int64]bool{}
	if err := scanRouteRows(ctx, tx, `SELECT id FROM v2_node_address_group WHERE enabled=1`, func(r *sql.Rows) error {
		var sid int64
		if err := r.Scan(&sid); err != nil {
			return err
		}
		enabled[sid] = true
		return nil
	}); err != nil {
		return nil, err
	}
	if c.Scope < 0 || c.Scope > 0 && !enabled[c.Scope] {
		return nil, errors.New("指定的承接范围未启用")
	}
	var conflicting int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM v2_entry_maintenance)
  +(SELECT count(*) FROM v2_entry_incident WHERE closed_at=0)
  +(SELECT count(*) FROM v2_entry_assignment)
  +(SELECT count(*) FROM v2_entry_feedback_member)
  +(SELECT count(*) FROM v2_entry_scope_policy)
  +(SELECT count(*) FROM v2_entry_restriction)
  +(SELECT count(*) FROM v2_entry_origin_map)
  +(SELECT count(*) FROM v2_dispatch_investigation_group WHERE address_id<>0 OR (active AND temporary_host<>''))
  +(SELECT count(*) FROM v2_entry_scope_member s JOIN v2_dispatch_investigation_member m USING(user_id,link_id)
    JOIN v2_dispatch_investigation_group g ON g.id=m.group_id LEFT JOIN v2_user a ON a.id=s.user_id
    WHERE NOT g.active OR g.route_scope<>'business' OR a.id IS NULL)
  +(SELECT count(*) FROM v2_dispatch_global_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
    LEFT JOIN v2_user a ON a.id=m.user_id WHERE g.active AND (g.route_scope<>'global' OR a.id IS NULL))
  +(SELECT count(*) FROM v2_node_address_rule WHERE enabled=1 AND archived_at=0 AND COALESCE(extra_nodes::text,'[]') NOT IN ('[]','null',''))`).Scan(&conflicting); err != nil {
		return nil, err
	}
	if conflicting != 0 {
		return nil, fmt.Errorf("有 %d 条未收尾维护、临时入口、旧附加节点或无效归属，需先处理，未切换", conflicting)
	}
	bindings := map[int64]bool{}
	for _, node := range nodes {
		if node.Address > 0 && !node.Independent && enabled[node.Address] {
			bindings[node.Address] = true
		}
	}
	if err := readLegacyTransfers(ctx, tx, bindings, links); err != nil {
		return nil, err
	}
	if c.KeepDirect {
		if err := verifiedRetainedScopes(ctx, tx, bindings, links); err != nil {
			return nil, err
		}
	}
	proven := map[int64]int64{}
	if c.InferScopes {
		if err := inferLegacyScopes(ctx, tx, links, proven); err != nil {
			return nil, err
		}
	}
	out := map[int64]int64{}
	err := scanRouteRows(ctx, tx, `SELECT g.id,g.host,COALESCE(min(s.address_id),0),COALESCE(max(s.address_id),0),
 g.ordinary_host,g.ordinary_address_group_id,g.lifecycle_role,g.route_scope,`+routeFeedbackSQL+`
 FROM v2_dispatch_investigation_group g LEFT JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
 LEFT JOIN v2_entry_scope_member s USING(user_id,link_id) WHERE g.active GROUP BY g.id,g.host ORDER BY g.id`, func(rows *sql.Rows) error {
		var id, lo, hi, ordinaryScope int64
		var host, ordinaryHost, role, scope string
		var feedback bool
		if err := rows.Scan(&id, &host, &lo, &hi, &ordinaryHost, &ordinaryScope, &role, &scope, &feedback); err != nil {
			return err
		}
		if lo != hi {
			return fmt.Errorf("分组 #%d 关联多个范围，须明确拆分后再迁移", id)
		}
		if !addrutil.IsIPOrHostname(u.NormalizeDispatchHost(host)) {
			return fmt.Errorf("分组 #%d 没有有效的常用地址", id)
		}
		sid := lo
		if ordinaryHost != "" || ordinaryScope != 0 {
			if (role != "stable" && role != "whitelist") || scope != "business" || !addrutil.IsIPOrHostname(u.NormalizeDispatchHost(ordinaryHost)) || ordinaryScope <= 0 || !enabled[ordinaryScope] || !bindings[ordinaryScope] || (sid != 0 && sid != ordinaryScope) {
				return fmt.Errorf("分组 #%d 的普通入口、阶段与节点范围 #%d 不匹配，请先核对", id, ordinaryScope)
			}
			sid = ordinaryScope
		}
		if feedback {
			if _, assigned := c.GroupScopes[id]; assigned || sid != 0 {
				return fmt.Errorf("手动反馈组 #%d 不可迁入单个节点范围", id)
			}
			out[id] = 0
			return nil
		}
		if verified := proven[id]; verified != 0 {
			if sid != 0 && sid != verified {
				return fmt.Errorf("分组 #%d 与核实的范围 #%d 冲突", id, verified)
			}
			sid = verified
		}
		if supplied, ok := c.GroupScopes[id]; ok {
			if supplied <= 0 || sid != 0 && supplied != sid {
				return fmt.Errorf("分组 #%d 的指定范围与现有归属不符", id)
			}
			sid = supplied
		} else if sid == 0 {
			sid = c.Scope
		}
		if !enabled[sid] {
			return fmt.Errorf("分组 #%d 尚未指定可用的承接范围", id)
		}
		out[id] = sid
		return nil
	})
	if err != nil {
		return nil, err
	}
	for id := range c.GroupScopes {
		if out[id] == 0 {
			return nil, fmt.Errorf("指定的分组 #%d 不在启用名单", id)
		}
	}
	return out, nil
}

func writeMigration(ctx context.Context, tx *sql.Tx, st RouteState, scopes map[int64]int64, links legacyTransfers, c RouteMigration, nodes map[string]*RouteNode, r *RouteMigrationReport) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_route_backup(epoch,created_at,baseline)
 SELECT $1,$2,jsonb_build_object(
 'revision',$3::bigint,'groups',coalesce((SELECT jsonb_agg(jsonb_build_object('id',id,'scope',route_scope,'address',address_id,'revision',revision,'generation',generation,'host',host,
 'monitor',monitor_id,'ordinary_host',ordinary_host,'ordinary_scope',ordinary_address_group_id,
 'ordinary_revision',ordinary_entry_revision) ORDER BY id)
 FROM v2_dispatch_investigation_group WHERE active),'[]'::jsonb),
 'assignments',coalesce((SELECT jsonb_agg(to_jsonb(s) ORDER BY address_id,user_id) FROM v2_entry_scope_member s),'[]'::jsonb),
 'global',coalesce((SELECT jsonb_agg(to_jsonb(m) ORDER BY user_id) FROM v2_dispatch_global_member m),'[]'::jsonb),
 'independent',coalesce((SELECT jsonb_agg(jsonb_build_object('id',id,'excluded',exclude_independent) ORDER BY id) FROM v2_insider_rule),'[]'::jsonb),
 'routing',(SELECT to_jsonb(c)-'report' FROM v2_entry_routing c WHERE id=1))`, r.Epoch, st.At, st.Revision+1); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_restriction(user_id,source_group,confirmed_at)
  SELECT m.user_id,g.id,$1::bigint FROM v2_dispatch_investigation_group g JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
   JOIN v2_user a ON a.id=m.user_id WHERE g.active AND g.kind='confirmed' AND g.route_scope='business'
  UNION SELECT m.user_id,g.id,$1::bigint FROM v2_dispatch_investigation_group g JOIN v2_dispatch_global_member m ON m.group_id=g.id
   JOIN v2_user a ON a.id=m.user_id WHERE g.active AND g.kind='confirmed' AND g.route_scope='global'`, st.At); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group g SET address_id=s.value::integer
  FROM jsonb_each_text($1::jsonb) s WHERE g.active AND g.id=s.key::bigint`, entryJSON(scopes)); err != nil {
		return err
	}
	statements := []string{
		`INSERT INTO v2_entry_scope_policy(address_id) SELECT id FROM v2_node_address_group WHERE enabled=1`,
		`INSERT INTO v2_entry_origin_map(address_id,user_id,original_group,original_root,origin_host,group_id,reason)
  SELECT g.address_id,m.user_id,g.id,m.root_id,m.origin_host,g.id,CASE WHEN s.address_id=g.address_id THEN 'explicit' ELSE 'history' END
  FROM v2_dispatch_investigation_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
  LEFT JOIN v2_entry_scope_member s USING(user_id,link_id) WHERE g.active AND g.route_scope='business'`,
		`INSERT INTO v2_entry_origin_map(address_id,user_id,original_group,original_root,origin_host,group_id,reason)
  SELECT g.address_id,m.user_id,g.id,g.root_id,'*',g.id,CASE WHEN g.address_id=0 THEN 'feedback' ELSE 'global' END
  FROM v2_dispatch_global_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id WHERE g.active AND g.route_scope='global'`,
	}
	for _, q := range statements {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if err := transferPreScopeMemberships(ctx, tx, links, r); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE reason IN ('global','feedback')),
  count(*) FILTER(WHERE reason IN ('global','feedback') AND EXISTS(SELECT FROM v2_entry_origin_map x WHERE (m.address_id=0 OR x.address_id=m.address_id) AND x.user_id=m.user_id AND x.reason IN ('explicit','legacy_rule'))),
  (SELECT count(*) FROM v2_entry_restriction),
  (SELECT count(*) FROM v2_node_address_rule WHERE enabled=1 AND archived_at=0),
  (SELECT count(*) FROM v2_node_address_rule WHERE enabled=1 AND archived_at=0 AND coalesce(match_user_id_ranges::text,'[]') NOT IN ('[]','null',''))
  FROM v2_entry_origin_map m`).Scan(&r.Origins, &r.OldGlobal, &r.Overlap, &r.Restrictions, &r.DirectRules, &r.Ranges); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET route_scope='business' WHERE active AND route_scope='global' AND address_id>0`); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
  SELECT DISTINCT ON (address_id,user_id) address_id,user_id,group_id,$1,reason
  FROM v2_entry_origin_map WHERE reason IN ('explicit','legacy_rule','global')
  ORDER BY address_id,user_id,(reason='global') DESC`, st.At)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	r.Assignments = int(n)
	if c.KeepDirect {
		if err = retainDirectWinners(ctx, tx, st, links, r); err != nil {
			return err
		}
	}
	if c.KeepConditions {
		if err = retainConditionalMemberships(ctx, tx, st, nodes, links, r); err != nil {
			return err
		}
	}
	if err = convertRouteRoles(ctx, tx, st, r); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_routing SET enabled=true,auto_enabled=false,roles_adopted=true,switched_at=$1,epoch=$2,revision=revision+1 WHERE id=1`, st.At, r.Epoch); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE")
	return err
}

func MigrateRoutes(ctx context.Context, db *sql.DB, c RouteMigration) (RouteMigrationReport, error) {
	var r RouteMigrationReport
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if db == nil {
		return r, ErrUnavailable
	}
	if err := postgres.EnsureNodeAddressSchema(ctx, db); err != nil {
		return r, err
	}
	var nodeTables []string
	for _, protocol := range sortedRouteKeys(managedServerDefinitions) {
		name := managedServerDefinitions[protocol].table
		var ok bool
		if err := db.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&ok); err != nil {
			return r, err
		}
		if ok {
			nodeTables = append(nodeTables, name)
		}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='5s';SET LOCAL statement_timeout='90s';SET LOCAL forest.route_command='on'"); err != nil {
		return r, err
	}
	if err = lockRouteCutover(ctx, tx, nodeTables, strings.TrimSpace(c.Confirm) != ""); err != nil {
		return r, err
	}
	st, err := routeState(ctx, tx)
	if err != nil {
		return r, err
	}
	if c.KeepConditions && (!c.KeepDirect || c.AdoptRoles || c.Rollback) {
		return r, errors.New("仅首次迁移并保留直发时可以转换条件归属")
	}
	if c.AdoptRoles {
		return adoptRouteRoles(ctx, tx, st, c)
	}
	if c.Rollback {
		return reverseMigration(ctx, tx, c, st)
	}
	if st.Enabled {
		return r, errors.New("已切换，无需再次迁移")
	}
	r.Epoch = st.Epoch + 1
	r.Snapshot = st.Snapshot
	nodes, err := routeNodes(ctx, tx)
	if err != nil {
		return r, err
	}
	links := legacyTransfers{}
	scopes, err := migrateScopes(ctx, tx, c, nodes, links)
	if err != nil {
		return r, err
	}
	if err = checkMigrationOverrides(ctx, tx); err != nil {
		return r, err
	}
	r.Groups = len(scopes)
	baseline, err := previewMigrationHash(ctx, tx)
	if err != nil {
		return r, err
	}
	for _, key := range sortedRouteKeys(nodes) {
		n := nodes[key]
		if n.Visible && !u.ValidRoutePorts(n.Port) {
			return r, fmt.Errorf("节点 %s 的连接端口无效，请逐项检查端口和范围后再迁移", key)
		}
		if n.Independent && n.Address != 0 {
			return r, fmt.Errorf("独立节点 %s 存在普通绑定，先解除后再迁移", key)
		}
	}
	old, err := u.NewRouteAudit(ctx, tx, st.At, true)
	if err != nil {
		return r, err
	}
	if err = writeMigration(ctx, tx, st, scopes, links, c, nodes, &r); err != nil {
		return r, err
	}
	next, err := u.NewRouteAudit(ctx, tx, st.At, false)
	if err != nil {
		return r, err
	}
	outcomes, err := auditRouteSwitch(ctx, tx, st, nodes, old, next, &r)
	if err != nil {
		return r, err
	}
	// Sequence values advance even on rolled-back previews. Compare the
	// reviewed destinations, changes, database identity and configuration.
	r.Revision = entryDigest([]any{baseline, c.InferScopes, c.KeepDirect, c.KeepConditions, r.directProofs, scopes, nodes, st.Revision, r, outcomes})
	if strings.TrimSpace(c.Confirm) == "" {
		return r, nil
	}
	if c.Confirm != r.Revision {
		return r, errors.New("预览与当前配置或下发结果不一致，未切换，请重新预览")
	}
	if r.changesVisibility() {
		return r, errors.New("存在可见范围变化，先独立复核权限后再切换")
	}
	r.publishDirectGroups()
	if err = reconcileMigratedPool(ctx, tx, st.At); err != nil {
		return r, err
	}
	r.Applied = true
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_routing SET report=$1::jsonb WHERE id=1`, entryJSON(r)); err != nil {
		return r, err
	}
	if err = tx.Commit(); err != nil {
		r.Applied = false
		return r, err
	}
	return r, nil
}
func routeOutcomeDigest(v []u.RouteDecision) string {
	type line struct {
		User     int64
		Node     string
		Decision comparedRoute
	}
	out := make([]line, len(v))
	for i, r := range v {
		out[i] = line{r.User, r.Node, comparedRoute{r.Host, r.Source, r.Group, r.Address, r.Rule, r.Port, r.Unknown}}
	}
	return entryDigest(out)
}
func auditRouteSwitch(ctx context.Context, tx *sql.Tx, st RouteState, nodes map[string]*RouteNode, old, next *u.RouteAudit, r *RouteMigrationReport) ([]string, error) {
	valid, other := map[int64]bool{}, map[int64]bool{}
	err := scanRouteRows(ctx, tx, `SELECT u.id,COALESCE(`+u.AddressValidSQL()+`,false) FROM v2_user u WHERE `+u.RouteDownloadableSQL(), func(rows *sql.Rows) error {
		var uid int64
		var eligible bool
		if err := rows.Scan(&uid, &eligible); err != nil {
			return err
		}
		if eligible {
			valid[uid] = true
		} else {
			other[uid] = true
		}
		return nil
	}, st.At)
	if err != nil {
		return nil, err
	}
	// Bound peak memory by the number of decisions per batch rather than
	// eligible subscribers multiplied by nodes, clients and comparison modes.
	var outcomes []string
	empty := ""
	for _, job := range []struct {
		dest       *RouteComparison
		set        map[int64]bool
		underlying bool
		ua         *string
	}{{&r.Effective, valid, false, nil}, {&r.Underlying, valid, true, nil}, {&r.Other, other, false, nil}, {&r.EmptyClient, valid, false, &empty}} {
		job.dest.Sources = map[string]int{}
		job.dest.Differences = []RouteDifference{}
		ids := sortedRouteKeys(job.set)
		for len(ids) > 0 {
			n := min(len(ids), max(1, min(512, 16000/max(len(nodes), 1))))
			batch := ids[:n]
			ids = ids[n:]
			before, err := old.Batch(ctx, batch, job.underlying, job.ua)
			if err != nil {
				return nil, err
			}
			after, err := next.Batch(ctx, batch, job.underlying, job.ua)
			if err != nil {
				return nil, err
			}
			r.normalizeProposedGroups(after)
			selected := make(map[int64]bool, n)
			for _, id := range batch {
				selected[id] = true
			}
			detail, err := compareRouteMigration(before, after, selected)
			if err != nil {
				return nil, err
			}
			job.dest.merge(detail)
			outcomes = append(outcomes, routeOutcomeDigest(before), routeOutcomeDigest(after))
		}
	}
	for uid := range other {
		valid[uid] = true
	}
	release, err := auditFeedbackRelease(ctx, tx, valid, old, next, r)
	if err != nil {
		return nil, err
	}
	return append(outcomes, release...), nil
}

func (r RouteMigrationReport) changesVisibility() bool {
	for _, c := range []RouteComparison{r.Effective, r.Underlying, r.Other, r.EmptyClient, r.FeedbackRelease} {
		if c.Added+c.Removed > 0 {
			return true
		}
	}
	return false
}

// Acquire every relevant table before the first query establishes a
// repeatable-read snapshot. Do not block subscriber reads. A final cutover
// serializes account activation/deletion while it rechecks the reviewed list.
// A dry run does not take a write-blocking lock on the user table.
func lockRouteCutover(ctx context.Context, tx *sql.Tx, tables []string, confirm bool) error {
	base := []string{"v2_node_address_group", "v2_node_address_rule", "v2_node_address_binding", "v2_insider_rule",
		"v2_dispatch_investigation_group", "v2_dispatch_investigation_member", "v2_dispatch_global_member", "v2_entry_scope_member", "v2_entry_scope",
		"v2_entry_routing", "v2_entry_assignment", "v2_entry_feedback_member", "v2_dispatch_investigation_settings", "v2_entry_maintenance", "v2_entry_scope_policy", "v2_entry_restriction", "v2_entry_origin_map", "v2_entry_route_backup", "v2_entry_change"}
	if confirm {
		base = append(base, "v2_user")
	}
	base = append(base, tables...)
	if _, err := tx.ExecContext(ctx, "LOCK TABLE "+joinQuotedIdentifiers(base)+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return fmt.Errorf("切换前锁定配置失败，请在无并发变更时重试: %w", err)
	}
	// A running background writer may already hold the advisory lock and be
	// waiting for one of these tables. Fail immediately instead of deadlocking.
	return acquireInvestigationLock(ctx, tx, false)
}
