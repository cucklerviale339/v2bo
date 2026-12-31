package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	u "forest/go-api/internal/user"
)

// A relation survives both a change of host and a move to a child group.
// Proof is reviewed at upgrade/restore time only. It never drives routing.
const scopeRelation = `jsonb_build_array(m.root_id,m.origin_host,m.group_id,m.entry_version,
 g.active,g.route_scope,g.generation,g.host,g.temporary_host,g.ordinary_host,
 g.ordinary_address_group_id,g.ordinary_entry_revision)::text`

type scopeTransfer struct {
	User  int64  `json:"uid"`
	Link  int64  `json:"link"`
	Rule  int64  `json:"rule"`
	Proof string `json:"proof"`
}

type scopeEvidence struct {
	At                                                                         int64
	Before, After, Membership, Backup                                          string `json:",omitempty"`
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
		// The provenance label may change from conditional to explicit when
		// converting the same relation. No delivery coordinate may change.
		if m.ID != n.ID || m.Valid != n.Valid || m.Outside != n.Outside || !slices.EqualFunc(m.Routes, n.Routes, func(x, y u.AddressRoute) bool {
			x.ByBranch, y.ByBranch = false, false
			return x == y
		}) {
			return errors.New("地址组成员或下发来源发生变化")
		}
	}
	return nil
}

// Consider all existing accounts. A global override or a special rule can end,
// and an expired account can be renewed. Never assign by current host alone.
func collectScopeTransfers(ctx context.Context, tx *sql.Tx, id int64, rules []u.AddressRuleSpec, incoming []int64, root int64, source string) ([]scopeTransfer, error) {
	attached, err := rulePathOrigins(ctx, tx, rules)
	if err != nil {
		return nil, err
	}
	layout := u.NewAddressLayout(rules)
	var extras []u.AddressRuleSpec
	for _, r := range rules {
		if len(r.ExtraNodes) > 0 {
			extras = append(extras, r)
		}
	}
	special := u.NewAddressLayout(extras)
	// Admission already knows the single source and the complete ID batch.
	// Discard non-winners before reading or serializing membership proofs.
	// A full migration (nil incoming) must still inspect every relation.
	winner := func(id int64, origin string) int64 {
		r := layout.Winner(id)
		if r.ID <= 0 || special.Winner(id).ID > 0 || (attached != nil && attached[r.ID] != origin) || u.NormalizeDispatchHost(r.Host) != origin {
			return 0
		}
		return r.ID
	}
	args := []any{id}
	var restrict string
	if incoming != nil {
		candidates := make([]int64, 0, len(incoming))
		for _, uid := range incoming {
			if winner(uid, source) > 0 {
				candidates = append(candidates, uid)
			}
		}
		if len(candidates) == 0 {
			return nil, nil
		}
		args = append(args, candidates, root, source)
		restrict = " AND m.user_id=ANY($2::bigint[]) AND m.root_id=$3 AND m.origin_host=$4"
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.user_id,m.link_id,m.origin_host,`+scopeRelation+`
 FROM v2_dispatch_investigation_member m
 JOIN v2_user u ON u.id=m.user_id
 JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 WHERE g.active AND g.route_scope='business' AND g.host<>''
 AND (g.ordinary_address_group_id=0 OR g.ordinary_host='' OR g.ordinary_address_group_id=$1)
 `+restrict+`
 ORDER BY m.user_id,m.link_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scopeTransfer
	for rows.Next() {
		var x scopeTransfer
		var origin string
		if err = rows.Scan(&x.User, &x.Link, &origin, &x.Proof); err != nil {
			return nil, err
		}
		x.Rule = winner(x.User, origin)
		if x.Rule == 0 {
			continue
		}
		if len(out) > 0 && out[len(out)-1].User == x.User {
			return nil, fmt.Errorf("用户 %d 有多个候选业务分配，请先核对", x.User)
		}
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
	plan, err := planEntryScope(ctx, tx, configs[0])
	if err != nil {
		return evidence, err
	}
	if len(plan.links) == 0 {
		return evidence, errors.New("没有能唯一确定归属的成员")
	}
	return saveEntryScope(ctx, tx, plan, at, true)
}

type scopePlan struct {
	old, next NodeAddressGroupRecord
	links     []scopeTransfer
}

func planEntryScope(ctx context.Context, tx *sql.Tx, old NodeAddressGroupRecord) (scopePlan, error) {
	p := scopePlan{old: old}
	links, err := collectScopeTransfers(ctx, tx, old.ID, activeRules(old), nil, 0, "")
	if err != nil || len(links) == 0 {
		return p, err
	}
	p.links = links
	p.next, _, err = splitScopeRules(old, links)
	return p, err
}

// Only the test harness requests full route enumeration. The updater proves
// equivalence from disjoint selectors and exact relation identity, and compares
// the two ownership catalogs for the entire transaction.
func saveEntryScope(ctx context.Context, tx *sql.Tx, p scopePlan, at int64, enumerate bool) (scopeEvidence, error) {
	old, next, links := p.old, p.next, p.links
	id := old.ID
	evidence := scopeEvidence{At: at, Original: len(activeRules(old)), Retained: len(activeRules(next)), Bound: len(links), Before: addressRevision(old), Membership: entryDigest(links)}
	var before scopeSnapshot
	var err error
	if enumerate {
		before, err = scopeState(ctx, tx, id, at)
		if err != nil {
			return evidence, err
		}
	}
	var backup string
	if err = tx.QueryRowContext(ctx, `INSERT INTO v2_entry_scope(address_id,migrated_at,previous_rules,previous_updated_at)
 SELECT $1,$2,jsonb_agg(to_jsonb(r) ORDER BY r.id),$3 FROM v2_node_address_rule r WHERE r.group_id=$1
 RETURNING previous_rules::text`, id, time.Now().Unix(), old.UpdatedAt).Scan(&backup); err != nil {
		return evidence, err
	}
	evidence.Backup = entryDigest(backup)
	if err = insertScopeLinks(ctx, tx, id, links); err != nil {
		return evidence, err
	}
	if err = writeAddressGroup(ctx, tx, old, &next, &AddressPlan{}); err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return evidence, err
	}
	if _, err = tx.ExecContext(ctx, `SET CONSTRAINTS ALL DEFERRED`); err != nil {
		return evidence, err
	}
	saved, err := listAddressConfig(ctx, tx, &id)
	if err != nil {
		return evidence, err
	}
	if len(saved) != 1 || !scopeConfigMatches(next, saved[0]) {
		return evidence, errors.New("地址组或剩余规则复核失败")
	}
	evidence.After = addressRevision(saved[0])
	check, err := readScopeLinks(ctx, tx, id)
	if err != nil {
		return evidence, err
	}
	if !reflect.DeepEqual(check, links) {
		return evidence, errors.New("成员关联或分组版本与升级前不符")
	}
	if enumerate {
		after, e := scopeState(ctx, tx, id, at)
		if e != nil {
			return evidence, e
		}
		if err = compareScopeState(before, after); err != nil {
			return evidence, err
		}
		r := before.report
		evidence.Accounts, evidence.Valid, evidence.Direct, evidence.Covered, evidence.Hosts = len(r.All), r.Total, r.Direct, r.Covered, len(r.Hosts)
		for _, node := range before.routes {
			if node.Address == id {
				evidence.Routes++
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE v2_entry_scope SET retained_rules=COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)
 FROM v2_node_address_rule r WHERE r.group_id=$1),'[]'::jsonb),evidence=$2::jsonb WHERE address_id=$1`, id, entryJSON(evidence)); err != nil {
		return evidence, err
	}
	return evidence, writeVersion(ctx, tx, old, saved[0], scopeUpgradeAction, 0)
}

func scopeConfigMatches(want, got NodeAddressGroupRecord) bool {
	if want.ID != got.ID || want.Enabled != got.Enabled || want.FixedHost != got.FixedHost || want.Name != got.Name || want.Description != got.Description || !reflect.DeepEqual(want.Bindings, got.Bindings) || len(want.Rules) != len(got.Rules) {
		return false
	}
	for i, r := range want.Rules {
		if r.ID != got.Rules[i].ID || !sameAddressRule(r, got.Rules[i]) {
			return false
		}
	}
	return true
}

func readScopeLinks(ctx context.Context, tx *sql.Tx, id int64) (out []scopeTransfer, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.user_id,b.link_id,b.old_rule_id,`+scopeRelation+`
 FROM v2_entry_scope_member b JOIN v2_dispatch_investigation_member m USING(user_id,link_id)
 JOIN v2_dispatch_investigation_group g ON g.id=m.group_id WHERE b.address_id=$1 ORDER BY b.user_id,b.link_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x scopeTransfer
		if err = rows.Scan(&x.User, &x.Link, &x.Rule, &x.Proof); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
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
