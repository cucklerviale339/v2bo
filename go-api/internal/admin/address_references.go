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

// Check stored original-entry references, including frozen and expired accounts.
// This is a configuration consistency check. It never asks for an alternate
// subscription, nor uses any live delivery or probe endpoint.
func checkAddressReferences(ctx context.Context, tx *sql.Tx, old, next NodeAddressGroupRecord, p *AddressPlan) error {
	bound, err := checkScopeChange(ctx, tx, old, next, p)
	if err != nil {
		return err
	}
	type key struct {
		rule, group, root int64
		origin            string
	}
	current := u.NewAddressLayout(activeRules(old))
	pending := u.NewAddressLayout(activeRules(next))
	prior, future := ruleMap(old), ruleMap(next)
	hosts := map[string][]int64{}
	for _, r := range old.Rules {
		if r.Host != "" {
			h := u.NormalizeDispatchHost(r.Host)
			hosts[h] = append(hosts[h], r.ID)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.id,COALESCE(m.root_id,g.root_id),g.ordinary_address_group_id,COALESCE(m.origin_host,''),COALESCE(m.user_id,0)
 FROM v2_dispatch_investigation_group g LEFT JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
 WHERE g.active AND g.route_scope='business' ORDER BY g.id,m.user_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	refs := map[key]AddressReference{}
	linked := map[int64]bool{}
	for rows.Next() {
		var gid, root, ordinary, uid int64
		var h string
		if err := rows.Scan(&gid, &root, &ordinary, &h, &uid); err != nil {
			return err
		}
		if ordinary == old.ID && ordinary > 0 {
			linked[gid] = true
		}
		h = u.NormalizeDispatchHost(h)
		if uid == 0 || bound[uid] != 0 || len(hosts[h]) == 0 {
			continue
		}
		winner := current.Winner(uid)
		if winner.ID <= 0 || u.NormalizeDispatchHost(winner.Host) != h || len(winner.ExtraNodes) > 0 {
			// An inactive rule can be the only surviving record of a recovery host.
			if next.ID == 0 {
				p.Blocked = append(p.Blocked, fmt.Sprintf("仍有原入口 %s 的恢复依赖", h))
				return nil
			}
			for _, id := range hosts[h] {
				if (p.Rule > 0 && p.Rule != id) || prior[id].Enabled != 0 {
					continue
				}
				if n, exists := future[id]; exists && u.NormalizeDispatchHost(n.Host) == h {
					continue
				}
				if u.DispatchEntryContains(u.DispatchEntry{UserIDs: prior[id].MatchUserIDs, UserIDRanges: prior[id].MatchUserIDRanges}, uid) {
					k := key{id, gid, root, h}
					v := refs[k]
					v.Rule = id
					v.Group = gid
					v.Root = root
					v.Origin = h
					v.Users++
					v.Lost++
					refs[k] = v
				}
			}
			continue
		}
		n := pending.Winner(uid)
		lost := n.ID == 0 || len(n.ExtraNodes) > 0 || u.NormalizeDispatchHost(n.Host) != h
		if p.Rule > 0 && p.Rule != winner.ID && !lost && p.Rule != n.ID {
			continue
		}
		k := key{winner.ID, gid, root, h}
		v := refs[k]
		v.Rule = winner.ID
		v.Group = gid
		v.Root = root
		v.Origin = h
		v.Users++
		if lost {
			v.Lost++
		}
		refs[k] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	lost := 0
	for _, v := range refs {
		p.References = append(p.References, v)
		lost += v.Lost
	}
	for gid := range linked {
		p.References = append(p.References, AddressReference{Group: gid, Ordinary: true})
	}
	slices.SortFunc(p.References, func(a, b AddressReference) int {
		if a.Group != b.Group {
			return int(a.Group - b.Group)
		}
		return int(a.Rule - b.Rule)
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
