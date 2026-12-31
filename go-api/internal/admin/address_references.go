package admin

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"

	u "forest/go-api/internal/user"
)

type AddressConflict = u.AddressConflict
type AddressReference struct {
	Rule, Group, Root int64
	Origin            string
	Users, Lost       int
	Ordinary          bool
}

func addressPreviewAllowed() bool { return os.Getenv("FOREST_TEST_ADDRESS_PREVIEW") == "1" }

// Production writes require explicit, separate opt-in. A test snapshot can
// never be enabled using the normal operations flag.
func entryOperationsAllowed() bool {
	if addressPreviewAllowed() {
		return true
	}
	return os.Getenv("FOREST_ENTRY_OPERATIONS") == "1" && os.Getenv("FOREST_ADDRESS_SNAPSHOT") == ""
}
func addressClock() (int64, int64) {
	if addressPreviewAllowed() {
		if n, _ := strconv.ParseInt(os.Getenv("FOREST_ADDRESS_SNAPSHOT"), 10, 64); n > 0 {
			return n, n
		}
	}
	return time.Now().Unix(), 0
}
func activeRules(g NodeAddressGroupRecord) []u.AddressRuleSpec {
	rules := make([]u.AddressRuleSpec, 0, len(g.Rules))
	for _, r := range g.Rules {
		if r.Enabled != 1 || r.ArchivedAt > 0 {
			continue
		}
		rules = append(rules, u.AddressRuleSpec{ID: r.ID, GroupID: g.ID, Host: r.Host, MatchUserIDs: r.MatchUserIDs, MatchUserIDRanges: r.MatchUserIDRanges, ExtraNodes: r.ExtraNodes, ExtraNodesPosition: r.ExtraNodesPosition})
	}
	return rules
}
func addressConflicts(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord) ([]AddressConflict, error) {
	ids, valid, err := addressAccounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	excluded, err := u.AddressExclusions(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids = slices.DeleteFunc(ids, excluded)
	valid = slices.DeleteFunc(valid, excluded)
	rules := activeRules(g)
	return u.NewAddressLayout(rules).Conflicts(rules, ids, valid), nil
}
func addressAccounts(ctx context.Context, tx *sql.Tx) ([]int64, []int64, error) {
	now, _ := addressClock()
	rows, err := tx.QueryContext(ctx, `SELECT u.id,COALESCE(p.id IS NOT NULL AND `+u.AddressValidSQL()+`,false)
 FROM v2_user u LEFT JOIN v2_plan p ON p.id=u.plan_id ORDER BY u.id`, now)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids, valid []int64
	for rows.Next() {
		var id int64
		var ok bool
		if err := rows.Scan(&id, &ok); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		if ok {
			valid = append(valid, id)
		}
	}
	return ids, valid, rows.Err()
}

// Identify recovery ownership by selector and user, never by an equal host
// alone. Both the report and the mutation guard use the same mapping. Read
// dormant selectors only when no live selector already preserves the origin.
func walkAddressReferences(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord, visit func(rule, group, root, uid int64, origin string)) error {
	hosts := map[string]bool{}
	inactive := map[string][]NodeAddressRuleRecord{}
	for _, r := range g.Rules {
		if r.Host == "" || len(r.ExtraNodes) > 0 {
			continue
		}
		h := u.NormalizeDispatchHost(r.Host)
		hosts[h] = true
		if r.Enabled == 0 {
			inactive[h] = append(inactive[h], r)
		}
	}
	if len(hosts) == 0 {
		return nil
	}
	current := u.NewAddressLayout(activeRules(g))
	attached, err := addressRulePaths(ctx, tx, g)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.group_id,m.root_id,m.user_id,m.origin_host
 FROM v2_dispatch_investigation_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 WHERE g.active AND g.route_scope='business'
 AND (g.ordinary_address_group_id=0 OR g.ordinary_address_group_id=$1 OR g.ordinary_host='')
 AND NOT EXISTS(SELECT 1 FROM v2_entry_scope_member b WHERE b.address_id=$1 AND b.user_id=m.user_id)
 ORDER BY m.group_id,m.user_id,m.root_id`, g.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var group, root, uid int64
		var origin string
		if err = rows.Scan(&group, &root, &uid, &origin); err != nil {
			return err
		}
		h := u.NormalizeDispatchHost(origin)
		if !hosts[h] {
			continue
		}
		winner := current.Winner(uid)
		if winner.ID > 0 && (attached == nil || attached[winner.ID] == h) && len(winner.ExtraNodes) == 0 && u.NormalizeDispatchHost(winner.Host) == h {
			visit(winner.ID, group, root, uid, h)
			continue
		}
		for _, r := range inactive[h] {
			if attached != nil && attached[r.ID] != h {
				continue
			}
			if u.DispatchEntryContains(u.DispatchEntry{UserIDs: r.MatchUserIDs, UserIDRanges: r.MatchUserIDRanges}, uid) {
				visit(r.ID, group, root, uid, h)
			}
		}
	}
	return rows.Err()
}

func loadAddressRecovery(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord, out *AddressReport) error {
	out.Recovery = map[string][]int64{}
	out.RuleRecovery = map[int64][]int64{}
	rules := ruleMap(g)
	appendUnique := func(ids []int64, id int64) []int64 {
		if len(ids) == 0 || ids[len(ids)-1] != id {
			return append(ids, id)
		}
		return ids
	}
	return walkAddressReferences(ctx, tx, g, func(rule, group, root, uid int64, origin string) {
		out.RuleRecovery[rule] = appendUnique(out.RuleRecovery[rule], group)
		host := rules[rule].Host
		out.Recovery[host] = appendUnique(out.Recovery[host], group)
	})
}

// Check stored original-entry references, including frozen and expired accounts.
// This is a configuration consistency check. It never asks for an alternate
// subscription, nor uses any live delivery or probe endpoint.
func checkAddressReferences(ctx context.Context, tx *sql.Tx, old, next NodeAddressGroupRecord, p *AddressPlan) error {
	_, err := checkScopeChange(ctx, tx, old, next, p)
	if err != nil {
		return err
	}
	type key struct {
		rule, group, root int64
		origin            string
	}
	attached, err := addressRulePaths(ctx, tx, next)
	if err != nil {
		return err
	}
	pending := u.NewAddressLayout(activeRules(next))
	prior, future := ruleMap(old), ruleMap(next)
	refs := map[key]AddressReference{}
	err = walkAddressReferences(ctx, tx, old, func(rule, gid, root, uid int64, h string) {
		lost := false
		if prior[rule].Enabled == 0 {
			if p.Rule > 0 && p.Rule != rule {
				return
			}
			n, ok := future[rule]
			// Editing dormant rules may remove the user while keeping the host.
			if ok && (attached == nil || attached[n.ID] == h) && len(n.ExtraNodes) == 0 && u.NormalizeDispatchHost(n.Host) == h &&
				u.DispatchEntryContains(u.DispatchEntry{UserIDs: n.MatchUserIDs, UserIDRanges: n.MatchUserIDRanges}, uid) {
				return
			}
			lost = true
		} else {
			n := pending.Winner(uid)
			lost = n.ID == 0 || (attached != nil && attached[n.ID] != h) || len(n.ExtraNodes) > 0 || u.NormalizeDispatchHost(n.Host) != h
			if p.Rule > 0 && p.Rule != rule && !lost && p.Rule != n.ID {
				return
			}
		}
		k := key{rule, gid, root, h}
		v := refs[k]
		v.Rule, v.Group, v.Root, v.Origin = rule, gid, root, h
		v.Users++
		if lost {
			v.Lost++
		}
		refs[k] = v
	})
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM v2_dispatch_investigation_group
 WHERE active AND route_scope='business' AND ordinary_address_group_id=$1`, old.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var linked []int64
	for rows.Next() {
		var gid int64
		if err = rows.Scan(&gid); err != nil {
			return err
		}
		linked = append(linked, gid)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	lost := 0
	for _, v := range refs {
		p.References = append(p.References, v)
		lost += v.Lost
	}
	for _, gid := range linked {
		p.References = append(p.References, AddressReference{Group: gid, Ordinary: true})
	}
	slices.SortFunc(p.References, func(a, b AddressReference) int {
		if a.Group != b.Group {
			return int(a.Group - b.Group)
		}
		if a.Rule != b.Rule {
			return int(a.Rule - b.Rule)
		}
		return int(a.Root - b.Root)
	})
	if next.ID == 0 && len(linked) > 0 {
		p.Blocked = append(p.Blocked, "仍存在普通节点的业务分组依赖")
	}
	if lost > 0 {
		p.Blocked = append(p.Blocked, fmt.Sprintf("将中断 %d 条原入口恢复关系，请先调整关联分组", lost))
	}
	if len(refs) > 0 && old.Enabled == 1 && next.Enabled == 0 {
		p.Warnings = append(p.Warnings, "停用地址组会让当前入口规则暂停生效")
	}
	if len(refs) > 0 && old.FixedHost != next.FixedHost {
		p.Warnings = append(p.Warnings, "统一入口变更会影响当前分组覆盖")
	}
	return nil
}
