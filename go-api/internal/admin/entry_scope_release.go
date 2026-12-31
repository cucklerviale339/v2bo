package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"forest/go-api/internal/platform/userselector"
	u "forest/go-api/internal/user"
)

const (
	scopeUpgradeAction = "按成员归属下发"
	scopeRestoreAction = "恢复成员转换前规则"
)

// EntryMemberOptions is used by cmd/ops only. Only the normal backend update
// is allowed to apply an unconfirmed, forward-only conversion of all groups.
type EntryMemberOptions struct {
	Paths    bool
	Address  int64
	Rollback bool
	Confirm  string
}

type EntryMemberChange struct {
	Address   int64  `json:"address"`
	Reason    string `json:"status"`
	Rules     int    `json:"active_rules"`
	Remaining int    `json:"remaining_rules"`
	Members   int    `json:"members"`
}

type EntryMemberReport struct {
	Paths     *EntryPathReport     `json:"paths,omitempty"`
	Feedback  *EntryFeedbackReport `json:"feedback,omitempty"`
	Status    string               `json:"status"`
	Committed bool                 `json:"committed"`
	Changes   []EntryMemberChange  `json:"groups,omitempty"`
	Digest    string               `json:"digest,omitempty"`
}

// UpgradeEntryRouting installs compatible empty schema separately. All
// changes to data share a transaction, locks, ownership checks and a commit.
func UpgradeEntryRouting(ctx context.Context, db *sql.DB) (EntryMemberReport, error) {
	return runEntryMembers(ctx, db, EntryMemberOptions{Paths: true}, true)
}

func UpdateEntryMembers(ctx context.Context, db *sql.DB) (EntryMemberReport, error) {
	return runEntryMembers(ctx, db, EntryMemberOptions{}, true)
}

func ReviewEntryMembers(ctx context.Context, db *sql.DB, opt EntryMemberOptions) (EntryMemberReport, error) {
	return runEntryMembers(ctx, db, opt, false)
}

// The preview is read-only. No subscription calls or receipt writes.
// A legacy installation must first have the existing scope guards installed.
// Recheck after locking, before taking the first serializable snapshot.
func runEntryMembers(ctx context.Context, db *sql.DB, opt EntryMemberOptions, update bool) (result EntryMemberReport, err error) {
	if opt.Address < 0 || (opt.Paths && opt.Address != 0) || (update && (opt.Rollback || opt.Address != 0 || opt.Confirm != "")) {
		return result, errors.New("入口转换参数无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var ready, pathsReady bool
	err = db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT FROM unnest(ARRAY[
 'v2_entry_scope','v2_entry_scope_member','v2_entry_routing','v2_address_audit','v2_entry_migrations',
 'v2_dispatch_investigation_group','v2_dispatch_investigation_member','v2_dispatch_global_member',
 'v2_entry_exit','v2_dispatch_stability_receipt',
 'v2_node_address_rule','v2_node_address_group','v2_node_address_binding',
 'v2_entry_incident','v2_entry_maintenance']) n WHERE to_regclass(n) IS NULL)
 AND (SELECT count(*)=3 FROM pg_trigger WHERE (tgrelid,tgname) IN
 ((to_regclass('v2_dispatch_investigation_group'),'entry_scope_guard_group'),
 (to_regclass('v2_dispatch_investigation_member'),'entry_scope_guard_move'),
 (to_regclass('v2_entry_scope_member'),'entry_scope_guard_binding')) AND tgenabled IN ('O','A')),
 `+pathSchemaInstalled).Scan(&ready, &pathsReady)
	if err != nil {
		return result, err
	}
	if !ready {
		result.Status = "旧库缺少成员关联结构或约束，保留当前配置"
		if opt.Confirm != "" {
			return result, errors.New(result.Status)
		}
		return result, nil
	}
	if !pathsReady && (update || opt.Confirm != "") {
		// Reject stale operator confirmation before any DDL. The data
		// transaction rechecks the digest under the normal write locks.
		if !update {
			preview := opt
			preview.Confirm = ""
			prior, e := runEntryMemberBatch(ctx, db, preview, false)
			if e != nil {
				return prior, e
			}
			if prior.Digest != opt.Confirm {
				return prior, errors.New("预检结果已变化，请重新核对")
			}
		}
		if err = preparePathSchema(ctx, db); err != nil {
			return result, fmt.Errorf("安装节点分配结构失败: %w", err)
		}
	}
	return runEntryMemberBatch(ctx, db, opt, update)
}

func runEntryMemberBatch(ctx context.Context, db *sql.DB, opt EntryMemberOptions, update bool) (result EntryMemberReport, err error) {
	write := update || opt.Confirm != ""
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: !write})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if write {
		if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='3s'`); err != nil {
			return result, err
		}
		// Acquire before the first SELECT. Normal subscriptions can keep reading.
		if _, err = tx.ExecContext(ctx, `LOCK TABLE v2_entry_routing,v2_node_address_group,v2_node_address_rule,
 v2_node_address_binding,v2_dispatch_investigation_group,v2_dispatch_investigation_member,v2_dispatch_global_member,
 v2_entry_scope,v2_entry_scope_member,v2_entry_incident,v2_entry_maintenance,v2_entry_migrations IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return result, err
		}
		// Lock node definitions before the first serializable snapshot. An
		// editor cannot reorder a branch between planning and publication.
		if opt.Paths {
			if err = lockInvestigationAddresses(ctx, tx); err != nil {
				return result, err
			}
		}
		if err = acquireInvestigationLock(ctx, tx, false); err != nil {
			return result, err
		}
	}
	var otherMode bool
	if err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM v2_entry_routing WHERE id=1 AND NOT enabled)`).Scan(&otherMode); err != nil {
		return result, err
	}
	if otherMode {
		result.Status = "站点已使用独立路由模式或缺少开关，保留当前配置"
		if opt.Confirm != "" {
			return result, errors.New(result.Status)
		}
		return result, nil
	}
	if write {
		if _, err = tx.ExecContext(ctx, "LOCK TABLE v2_entry_source,v2_entry_branch IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return result, err
		}
		if err = verifyPathSchema(ctx, tx); err != nil {
			return result, err
		}
	}
	var target *int64
	if opt.Address > 0 {
		target = &opt.Address
	}
	configs, err := listAddressConfig(ctx, tx, target)
	if err != nil {
		return result, err
	}
	if target != nil && len(configs) == 0 {
		return result, errors.New("地址组不存在")
	}
	var plans []scopePlan
	var proof []string
	for _, g := range configs {
		if opt.Paths && opt.Rollback {
			break
		} // Path rollback leaves the independent address-group conversion intact.
		change, p, e := reviewEntryScope(ctx, tx, g, opt.Rollback, update)
		if e != nil {
			return result, fmt.Errorf("地址组 #%d 核对失败: %w", g.ID, e)
		}
		result.Changes = append(result.Changes, change)
		if len(p.links) > 0 {
			plans = append(plans, p)
			proof = append(proof, entryDigest([]any{g.Revision, p.links, p.next.Revision}))
		}
	}
	var paths pathPlan
	var feedback feedbackPlan
	if opt.Paths {
		paths, err = reviewPaths(ctx, tx, configs, plans, opt.Rollback, update)
		if err != nil {
			return result, err
		}
		result.Paths = &paths.report
		if !opt.Rollback {
			feedback, err = reviewFeedback(ctx, tx, 0, nil, plans)
			if err != nil {
				return result, fmt.Errorf("核对手动反馈名单失败: %w", err)
			}
			if len(feedback.links) > 0 {
				result.Feedback = &feedback.report
			}
		}
	}
	if len(plans) == 0 && !paths.publish && !paths.restore && len(feedback.links) == 0 {
		if opt.Confirm != "" {
			return result, errors.New("没有可执行的转换，请重新核对")
		}
		result.Status = "无需变更"
		return result, nil
	}
	result.Digest = entryDigest([]any{"entry-members-v3", opt.Address, opt.Rollback, opt.Paths, result.Changes, proof, paths.proof, feedback.links})
	result.Status = "预检通过"
	if !write {
		return result, nil
	}
	if !update && opt.Confirm != result.Digest {
		return result, errors.New("预检结果已变化，请重新核对")
	}
	before, err := entryScopeOwnership(ctx, tx)
	if err != nil {
		return result, err
	}
	at, _ := addressClock()
	for _, p := range plans {
		if opt.Rollback {
			err = restoreEntryScope(ctx, tx, p)
		} else {
			_, err = saveEntryScope(ctx, tx, p, at, false)
		}
		if err != nil {
			return result, fmt.Errorf("地址组 #%d 转换失败: %w", p.old.ID, err)
		}
	}
	if err = applyPathPlan(ctx, tx, paths); err != nil {
		return result, err
	}
	if err = upgradeFeedback(ctx, tx, feedback, at); err != nil {
		return result, fmt.Errorf("手动反馈名单升级失败: %w", err)
	}
	after, err := entryScopeOwnership(ctx, tx)
	if err != nil {
		return result, err
	}
	if before != after {
		return result, errors.New("分组归属或探测目录发生变化，已取消转换")
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	result.Committed = true
	result.Status = "已提交"
	return result, nil
}

func reviewEntryScope(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord, rollback, automatic bool) (c EntryMemberChange, p scopePlan, err error) {
	c.Address = g.ID
	active := activeRules(g)
	c.Rules, c.Remaining = len(active), len(active)
	var migrated, hold bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_scope WHERE address_id=$1),
 COALESCE((SELECT action=$2 FROM v2_address_audit WHERE group_id=$1 AND action IN ($2,$3) ORDER BY id DESC LIMIT 1),false)`, g.ID, scopeRestoreAction, scopeUpgradeAction).Scan(&migrated, &hold)
	if err != nil {
		return
	}
	switch {
	case rollback && !migrated:
		c.Reason = "未转换"
	case !rollback && migrated:
		c.Reason = "已按成员下发"
	case rollback:
		c.Reason = "恢复原规则"
		p, c.Remaining, err = reviewScopeRestore(ctx, tx, g)
	case automatic && hold:
		c.Reason = "已回退，等待手动确认"
	case g.Enabled != 1:
		c.Reason = "已停用"
	case len(g.Bindings) == 0:
		c.Reason = "未绑定节点"
	case g.FixedHost != "":
		c.Reason = "统一入口"
	default:
		// The legacy selector uses enabled alone. Do not convert an
		// inconsistent archive until the operator resolves its state.
		for _, r := range g.Rules {
			if r.Enabled == 1 && r.ArchivedAt != 0 {
				c.Reason = "归档规则仍启用，需核对"
				return
			}
		}
		if len(active) == 0 {
			c.Reason = "没有启用的规则"
			return
		}
		for _, r := range active {
			if len(r.ExtraNodes) != 0 {
				c.Reason = "含额外节点，保留独立配置"
				return
			}
			if _, e := userselector.Compile(r.MatchUserIDs, r.MatchUserIDRanges); e != nil || r.Host == "" || r.Host == "*" || len(r.MatchUserIDs)+len(r.MatchUserIDRanges) == 0 {
				err = fmt.Errorf("规则 #%d 的用户范围或入口无效", r.ID)
				return
			}
		}
		p, err = planEntryScope(ctx, tx, g)
		if err != nil {
			return
		}
		if len(p.links) == 0 {
			c.Reason = "无可唯一关联的成员"
			return
		}
		c.Reason = "关联现有成员"
		c.Remaining = len(activeRules(p.next))
	}
	if err != nil || len(p.links) == 0 {
		return
	}
	busy, e := scopeUnderMaintenance(ctx, tx, p.links)
	if e != nil {
		err = e
		return
	}
	if busy {
		c.Reason = "正在处置故障或维护，保留当前配置"
		c.Remaining = c.Rules
		p = scopePlan{}
		return
	}
	c.Members = len(p.links)
	return
}

func scopeUnderMaintenance(ctx context.Context, tx *sql.Tx, links []scopeTransfer) (bool, error) {
	users, ids := make([]int64, len(links)), make([]int64, len(links))
	for i, v := range links {
		users[i], ids[i] = v.User, v.Link
	}
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM unnest($1::bigint[],$2::bigint[]) x(user_id,link_id)
 JOIN v2_dispatch_investigation_member m USING(user_id,link_id)
 JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 WHERE (g.temporary_host<>'' OR
 EXISTS(SELECT FROM v2_entry_maintenance t WHERE t.group_id=g.id) OR
 EXISTS(SELECT FROM v2_entry_incident i WHERE i.group_id=g.id AND i.closed_at=0)))`, users, ids).Scan(&busy)
	return busy, err
}

// Compare normalized ownership, without display-only labels identifying old
// rules. The probe catalog and the investigation roster have different readers.
func entryScopeOwnership(ctx context.Context, tx *sql.Tx) (string, error) {
	entries, groups, err := u.DispatchEntriesWithInvestigationMembersFrom(ctx, tx)
	if err != nil {
		return "", err
	}
	probes, err := u.MonitorDispatchEntriesFrom(ctx, tx)
	if err != nil {
		return "", err
	}
	for i := range entries {
		entries[i].Sources = nil
	}
	for i := range probes {
		probes[i].Sources = nil
	}
	return entryDigest([]any{entries, groups, probes}), nil
}

func reviewScopeRestore(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord) (p scopePlan, previous int, err error) {
	var raw []byte
	var backup string
	var intact bool
	err = tx.QueryRowContext(ctx, `SELECT evidence,previous_rules::text,
 (SELECT count(*) FROM jsonb_array_elements(previous_rules) r WHERE (r->>'enabled')::int=1 AND coalesce((r->>'archived_at')::bigint,0)=0),
 retained_rules=COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM v2_node_address_rule r WHERE r.group_id=$1),'[]'::jsonb)
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(previous_rules) r JOIN v2_node_address_rule x ON x.id=(r->>'id')::int WHERE x.group_id<>$1)
 FROM v2_entry_scope WHERE address_id=$1`, g.ID).Scan(&raw, &backup, &previous, &intact)
	if err != nil {
		return
	}
	var ev scopeEvidence
	if err = json.Unmarshal(raw, &ev); err != nil {
		return
	}
	p.old = g
	p.next.Revision = ev.Before
	if !intact || ev.Before == "" || ev.Backup != entryDigest(backup) || ev.After != addressRevision(g) {
		err = errors.New("地址、节点绑定或备份发生变化，禁止覆盖")
		return
	}
	p.links, err = readScopeLinks(ctx, tx, g.ID)
	if err == nil && (len(p.links) == 0 || len(p.links) != ev.Bound || entryDigest(p.links) != ev.Membership) {
		err = errors.New("成员、组别或入口版本已变化，禁止覆盖")
	}
	return
}

func restoreEntryScope(ctx context.Context, tx *sql.Tx, p scopePlan) error {
	id := p.old.ID
	// Restore exactly the old rows, including IDs, sort order and timestamps.
	// No user, business group, generation, or monitoring state is restored.
	for _, stmt := range []string{
		`DELETE FROM v2_entry_scope_member WHERE address_id=$1`,
		`DELETE FROM v2_node_address_rule WHERE group_id=$1`,
		`INSERT INTO v2_node_address_rule(id,group_id,name,host,match_user_ids,match_user_id_ranges,
 extra_nodes,extra_nodes_position,enabled,sort,created_at,updated_at,archived_at)
 SELECT r.id,r.group_id,r.name,r.host,r.match_user_ids,r.match_user_id_ranges,r.extra_nodes,r.extra_nodes_position,
 r.enabled,r.sort,r.created_at,r.updated_at,r.archived_at FROM v2_entry_scope s,
 LATERAL jsonb_populate_recordset(NULL::v2_node_address_rule,s.previous_rules) r WHERE s.address_id=$1 AND r.group_id=$1`,
		`UPDATE v2_node_address_group g SET updated_at=s.previous_updated_at FROM v2_entry_scope s WHERE g.id=$1 AND s.address_id=g.id`,
		`DELETE FROM v2_entry_scope WHERE address_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	saved, err := listAddressConfig(ctx, tx, &id)
	if err != nil {
		return err
	}
	if len(saved) != 1 || saved[0].Revision != p.next.Revision {
		return errors.New("恢复后规则与原配置不一致")
	}
	if err = restoreRulePaths(ctx, tx, saved[0].Rules); err != nil {
		return err
	}
	return writeVersion(ctx, tx, p.old, saved[0], scopeRestoreAction, 0)
}
