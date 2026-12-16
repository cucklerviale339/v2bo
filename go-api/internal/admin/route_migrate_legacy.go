package admin

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/userselector"
	"forest/go-api/internal/subscribelink"
)

// This is strictly an offline conversion. Only pre-V7 scopes can have their
// link restored from an old, unconditional winning rule AND an active roster.
// The archived data and previously migrated or explicitly exited users are
// never reselected on the live subscription path.
type legacyTransfers map[int64][]scopeTransfer

func readLegacyTransfers(ctx context.Context, tx *sql.Tx, bound map[int64]bool, linksByScope legacyTransfers) error {
	if len(bound) == 0 {
		return nil
	}
	already := map[int64]bool{}
	if err := scanRouteRows(ctx, tx, "SELECT address_id FROM v2_entry_scope", func(row *sql.Rows) error {
		var sid int64
		if err := row.Scan(&sid); err != nil {
			return err
		}
		already[sid] = true
		return nil
	}); err != nil {
		return err
	}
	for _, sid := range sortedRouteKeys(bound) {
		if already[sid] {
			continue
		}
		cfg, err := listAddressConfig(ctx, tx, &sid)
		if err != nil {
			return err
		}
		if len(cfg) != 1 || cfg[0].Enabled != 1 || cfg[0].FixedHost != "" {
			continue
		}
		rules := activeRules(cfg[0])
		if len(rules) == 0 {
			continue
		}
		links, err := collectScopeTransfers(ctx, tx, sid, rules, nil, 0, "")
		if err != nil {
			return fmt.Errorf("核对旧范围 #%d 的原始成员失败: %w", sid, err)
		}
		linksByScope[sid] = links
	}
	return nil
}

// Optional discovery is deliberately based on the immutable assignment key
// and the actual winning rule. Scope names, rate labels, current hosts and
// overlapping user IDs are never sufficient evidence of a group's owner.
func inferLegacyScopes(ctx context.Context, tx *sql.Tx, linksByScope legacyTransfers, proven map[int64]int64) error {
	for _, sid := range sortedRouteKeys(linksByScope) {
		if len(linksByScope[sid]) == 0 {
			continue
		}
		err := scanRouteRows(ctx, tx, `SELECT DISTINCT m.group_id
 FROM jsonb_to_recordset($1::jsonb) x(uid bigint,link bigint)
 JOIN v2_dispatch_investigation_member m ON (m.user_id,m.link_id)=(x.uid,x.link) ORDER BY m.group_id`, func(row *sql.Rows) error {
			var group int64
			if err := row.Scan(&group); err != nil {
				return err
			}
			if prior := proven[group]; prior != 0 && prior != sid {
				return fmt.Errorf("分组 #%d 的原成员同时命中范围 #%d 与 #%d，不能自动迁入单一范围", group, prior, sid)
			}
			proven[group] = sid
			return nil
		}, entryJSON(linksByScope[sid]))
		if err != nil {
			return err
		}
	}
	return nil
}

func transferPreScopeMemberships(ctx context.Context, tx *sql.Tx, linksByScope legacyTransfers, r *RouteMigrationReport) error {
	for _, sid := range sortedRouteKeys(linksByScope) {
		links := linksByScope[sid]
		if len(links) == 0 {
			continue
		}
		// Original link IDs, not a textual match on the group's current host,
		// identify candidates. A different destination is never guessed.
		var n int
		var wrong int64
		err := tx.QueryRowContext(ctx, `WITH wanted AS (
    SELECT m.user_id,m.root_id,m.origin_host,m.group_id,g.address_id
      FROM jsonb_to_recordset($2::jsonb) AS x(uid bigint,link bigint)
      JOIN v2_dispatch_investigation_member m ON (m.user_id,m.link_id)=(x.uid,x.link)
      JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
  ), converted AS (
    UPDATE v2_entry_origin_map o SET reason='legacy_rule' FROM wanted w
    WHERE w.address_id=$1 AND o.address_id=$1 AND o.user_id=w.user_id
      AND o.original_group=w.group_id AND o.original_root=w.root_id AND o.origin_host=w.origin_host
      AND o.reason='history'
    RETURNING o.user_id
  ) SELECT (SELECT count(*) FROM converted),COALESCE((SELECT min(group_id) FROM wanted WHERE address_id<>$1),0)`, sid, entryJSON(links)).Scan(&n, &wrong)
		if err != nil {
			return err
		}
		if wrong != 0 {
			return fmt.Errorf("旧分组 #%d 有可核实的范围 #%d 归属，与迁入范围不符，请指定正确范围或先拆分跨范围来源", wrong, sid)
		}
		if n != len(links) {
			return fmt.Errorf("范围 #%d 的迁入人数与旧成员证据不一致，已停止", sid)
		}
		r.LegacyLinks += n
	}
	return nil
}

// Editing and migration enforce the same priority. Exact IDs may override
// ranges, but two enabled exact lists or two ranges must not compete, even for
// IDs that have not yet registered. Never include extra node data in errors.
func checkMigrationOverrides(ctx context.Context, tx *sql.Tx) error {
	rules, err := loadGlobalMatches(ctx, tx)
	if err != nil {
		return err
	}
	for i, a := range rules {
		if !a.enabled {
			continue
		}
		if _, err = userselector.Compile(a.exact, a.ranges); err != nil {
			return fmt.Errorf("启用中的全局规则 #%d 含无效用户或编号范围", a.id)
		}
		if len(a.exact)+len(a.ranges) == 0 {
			return fmt.Errorf("启用中的全局规则 #%d 没有选择用户或范围，请先停用或补齐", a.id)
		}
		if a.host != "" && !addrutil.IsIPOrHostname(a.host) {
			return fmt.Errorf("全局规则 #%d 地址无效，请先修正", a.id)
		}
		for _, b := range rules[:i] {
			if !b.enabled {
				continue
			}
			if conflict := intersectGlobal(a, b); conflict != "" {
				return fmt.Errorf("全局规则 #%d 和 #%d 存在同级重叠 %s，先在内鬼管理处理", b.id, a.id, conflict)
			}
		}
	}
	return scanRouteRows(ctx, tx, `SELECT id,host,extra_nodes,extra_nodes_position FROM v2_insider_rule WHERE enabled=1 ORDER BY id`, func(row *sql.Rows) error {
		var id int64
		var host, raw, pos string
		if err := row.Scan(&id, &host, &raw, &pos); err != nil {
			return err
		}
		extra, err := subscribelink.DecodeList(raw)
		if err != nil {
			return fmt.Errorf("全局规则 #%d 的额外节点无法读取", id)
		}
		pos, err = subscribelink.NormalizePosition(pos)
		if err != nil {
			return fmt.Errorf("全局规则 #%d 的额外节点位置无效", id)
		}
		if strings.TrimSpace(host) == "" && len(extra) == 0 {
			return fmt.Errorf("全局规则 #%d 没有有效下发内容", id)
		}
		if strings.TrimSpace(host) != "" && len(extra) > 0 && pos == subscribelink.PositionReplace {
			return fmt.Errorf("全局规则 #%d 同时指定地址和整份替换，请先明确选择一种", id)
		}
		return nil
	})
}
