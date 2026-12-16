package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	u "forest/go-api/internal/user"
)

// This is an offline upgrade, deliberately not an HTTP command, startup task
// or background job. Run it on a locked snapshot and commit only after parity.
type scopeTransfer struct {
	User int64 `json:"uid"`
	Link int64 `json:"link"`
	Rule int64 `json:"rule"`
}

type scopeEvidence struct {
	At                                                                         int64
	Original, Retained, Bound, Accounts, Valid, Direct, Covered, Routes, Hosts int
}

type scopeSnapshot struct {
	routes    []u.EntryRoute
	inventory []u.DispatchEntry
	groups    map[int64]u.InvestigationMembers
	report    *u.AddressReport
}

func scopeState(ctx context.Context, tx *sql.Tx, id, at int64) (s scopeSnapshot, err error) {
	s.routes, err = u.EntryRoutes(ctx, tx, at)
	if err != nil {
		return
	}
	s.inventory, s.groups, err = u.DispatchEntriesWithInvestigationMembersFrom(ctx, tx)
	if err != nil {
		return
	}
	for i := range s.inventory {
		s.inventory[i].Sources = nil
	}
	s.report, err = u.AddressGroupReport(ctx, tx, id, -1, at, true, false)
	return
}

func compareScopeState(a, b scopeSnapshot) error {
	if !reflect.DeepEqual(a.routes, b.routes) {
		return errors.New("用户节点、地址或分配证据发生变化")
	}
	if !reflect.DeepEqual(a.inventory, b.inventory) || !reflect.DeepEqual(a.groups, b.groups) {
		return errors.New("监控入口或分组成员发生变化")
	}
	x, y := a.report, b.report
	if x.Total != y.Total || x.Direct != y.Direct || x.Covered != y.Covered || x.Hidden != y.Hidden || !reflect.DeepEqual(x.Hosts, y.Hosts) || len(x.All) != len(y.All) {
		return errors.New("下发汇总发生变化")
	}
	for i, m := range x.All {
		n := y.All[i]
		if m.ID != n.ID || m.Valid != n.Valid || m.Outside != n.Outside || !reflect.DeepEqual(m.Routes, n.Routes) {
			return errors.New("地址组成员或下发来源发生变化")
		}
	}
	return nil
}

// Consider all existing accounts. A global override or a special rule can end,
// and an expired account can be renewed. Never assign by current host alone.
func collectScopeTransfers(ctx context.Context, tx *sql.Tx, id int64, rules []u.AddressRuleSpec, incoming []int64, root int64, source string) ([]scopeTransfer, error) {
	layout := u.NewAddressLayout(rules)
	var extras []u.AddressRuleSpec
	for _, r := range rules {
		if len(r.ExtraNodes) > 0 {
			extras = append(extras, r)
		}
	}
	special := u.NewAddressLayout(extras)
	rows, err := tx.QueryContext(ctx, `SELECT m.user_id,m.link_id,m.origin_host
 FROM v2_dispatch_investigation_member m
 JOIN v2_user u ON u.id=m.user_id
 JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 WHERE g.active AND g.route_scope='business' AND g.host<>''
 AND (g.ordinary_address_group_id=0 OR g.ordinary_host='' OR g.ordinary_address_group_id=$1)
 AND ($2::bigint[] IS NULL OR (m.user_id=ANY($2::bigint[]) AND m.root_id=$3 AND m.origin_host=$4))
 ORDER BY m.user_id,m.link_id`, id, incoming, root, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scopeTransfer
	for rows.Next() {
		var x scopeTransfer
		var origin string
		if err = rows.Scan(&x.User, &x.Link, &origin); err != nil {
			return nil, err
		}
		r := layout.Winner(x.User)
		if r.ID <= 0 || special.Winner(x.User).ID > 0 || u.NormalizeDispatchHost(r.Host) != origin {
			continue
		}
		if len(out) > 0 && out[len(out)-1].User == x.User {
			return nil, fmt.Errorf("用户 %d 有多个候选业务分配，请先核对", x.User)
		}
		x.Rule = r.ID
		out = append(out, x)
	}
	return out, rows.Err()
}

func migrateEntryScope(ctx context.Context, tx *sql.Tx, id, at int64) (scopeEvidence, error) {
	var evidence scopeEvidence
	if tx == nil || id <= 0 || at <= 0 {
		return evidence, errors.New("缺少迁移事务、地址组或核算时间")
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7642309023)`); err != nil {
		return evidence, err
	}
	var mode string
	if err := tx.QueryRowContext(ctx, `SHOW transaction_isolation`).Scan(&mode); err != nil {
		return evidence, err
	}
	if mode != "serializable" {
		return evidence, errors.New("迁移需要串行化事务")
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT evidence FROM v2_entry_scope WHERE address_id=$1`, id).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &evidence)
		return evidence, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return evidence, err
	}
	configs, err := listAddressConfig(ctx, tx, &id)
	if err != nil {
		return evidence, err
	}
	if len(configs) != 1 || configs[0].Enabled != 1 || configs[0].FixedHost != "" || len(configs[0].Bindings) == 0 {
		return evidence, errors.New("仅转换启用中、有节点且未设置统一入口的地址组")
	}
	old := configs[0]
	active := activeRules(old)
	links, err := collectScopeTransfers(ctx, tx, id, active, nil, 0, "")
	if err != nil {
		return evidence, err
	}
	if len(links) == 0 {
		return evidence, errors.New("没有能唯一确定归属的成员")
	}
	next, kept, err := splitScopeRules(old, links)
	if err != nil {
		return evidence, err
	}
	before, err := scopeState(ctx, tx, id, at)
	if err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at)
 SELECT $1,$2,jsonb_agg(to_jsonb(r) ORDER BY r.id),$3 FROM v2_node_address_rule r WHERE r.group_id=$1`, id, time.Now().Unix(), old.UpdatedAt); err != nil {
		return evidence, err
	}
	if err = insertScopeLinks(ctx, tx, id, links); err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `ANALYZE v2_entry_scope_member`); err != nil {
		return evidence, err
	}
	if err = writeAddressGroup(ctx, tx, old, &next, &AddressPlan{}); err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return evidence, err
	}
	after, err := scopeState(ctx, tx, id, at)
	if err != nil {
		return evidence, err
	}
	if err = compareScopeState(before, after); err != nil {
		return evidence, err
	}
	r := before.report
	evidence = scopeEvidence{At: at, Original: len(active), Retained: kept, Bound: len(links), Accounts: len(r.All), Valid: r.Total, Direct: r.Direct, Covered: r.Covered, Hosts: len(r.Hosts)}
	for _, node := range before.routes {
		if node.Address == id {
			evidence.Routes++
		}
	}
	raw, err = json.Marshal(evidence)
	if err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_scope SET retained_rules=COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)
 FROM v2_node_address_rule r WHERE r.group_id=$1),'[]'::jsonb),evidence=$2::jsonb WHERE address_id=$1`, id, string(raw)); err != nil {
		return evidence, err
	}
	saved, err := listAddressConfig(ctx, tx, &id)
	if err != nil {
		return evidence, err
	}
	if len(saved) != 1 {
		return evidence, errors.New("地址组复核失败")
	}
	return evidence, writeVersion(ctx, tx, old, saved[0], "按成员归属下发", 0)
}
func splitScopeRules(old NodeAddressGroupRecord, links []scopeTransfer) (NodeAddressGroupRecord, int, error) {
	var active []u.AddressRuleSpec
	for _, r := range activeRules(old) {
		if len(r.ExtraNodes) == 0 {
			active = append(active, r)
		}
	}
	ids := make([]int64, len(links))
	for i, x := range links {
		ids[i] = x.User
	}
	rest, err := u.ScopeRemainders(active, ids)
	if err != nil {
		return old, 0, err
	}

	next := old
	next.Rules = nil
	retained := map[int64]u.AddressRuleSpec{}
	for _, r := range rest {
		retained[r.ID] = r
	}
	for _, r := range old.Rules {
		if r.Enabled == 1 && r.ArchivedAt == 0 && len(r.ExtraNodes) == 0 {
			kept, ok := retained[r.ID]
			if !ok {
				continue
			}
			r.MatchUserIDs = kept.MatchUserIDs
			r.MatchUserIDRanges = kept.MatchUserIDRanges
		}
		next.Rules = append(next.Rules, r)
	}

	return next, len(activeRules(next)), nil
}
func insertScopeLinks(ctx context.Context, tx *sql.Tx, id int64, links []scopeTransfer) error {
	data, err := json.Marshal(links)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_scope_member(address_id,user_id,link_id,old_rule_id)
 SELECT $1,uid,link,rule FROM jsonb_to_recordset($2::jsonb) AS x(uid bigint,link bigint,rule bigint)`, id, string(data))
	if err != nil {
		return err
	}
	if n, e := result.RowsAffected(); e != nil || int(n) != len(links) {
		return errors.New("归属数量不符")
	}

	return nil
}

// Enrollment already holds the same advisory lock as address edits. Only
// promote members in this batch, and only where an ordinary winning rule
// selects the exact origin admitted by the existing investigation workflow.
func bindAdmittedMembers(ctx context.Context, tx *sql.Tx, root int64, origin string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.address_id FROM v2_entry_scope s
 JOIN v2_node_address_group g ON g.id=s.address_id AND g.enabled=1 AND g.fixed_host=''
 WHERE EXISTS(SELECT 1 FROM v2_node_address_rule r WHERE r.group_id=g.id AND r.enabled=1 AND r.archived_at=0)
 ORDER BY s.address_id`)
	if err != nil {
		return err
	}
	var groups []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		groups = append(groups, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range groups {
		configs, err := listAddressConfig(ctx, tx, &id)
		if err != nil {
			return err
		}
		if len(configs) != 1 || len(configs[0].Bindings) == 0 {
			continue
		}
		old := configs[0]
		links, err := collectScopeTransfers(ctx, tx, id, activeRules(old), ids, root, origin)
		if err != nil {
			return err
		}
		if len(links) == 0 {
			continue
		}
		next, _, err := splitScopeRules(old, links)
		if err != nil {
			return err
		}
		if err = insertScopeLinks(ctx, tx, id, links); err != nil {
			return err
		}
		if err = writeAddressGroup(ctx, tx, old, &next, &AddressPlan{}); err != nil {
			return err
		}
		saved, err := listAddressConfig(ctx, tx, &id)
		if err != nil {
			return err
		}
		if len(saved) != 1 {
			return errors.New("新成员归属复核失败")
		}
		if err = writeVersion(ctx, tx, old, saved[0], "新成员按归属下发", 0); err != nil {
			return err
		}
	}
	return nil
}
