package admin

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"

	u "forest/go-api/internal/user"
)

// The existing stable/whitelist editor releases a visible assignment to its
// original business address. After conversion the original rule may no longer
// exist. Restore only this exact UID, never a historical range or whole rule.
// The caller verifies the host projection for changed and unrelated accounts
// before committing the edit. Normal moves, splits and recovery never use this.
func releaseScopedMembers(ctx context.Context, tx *sql.Tx, detach string) error {
	type release struct {
		user, rule int64
		host       string
	}
	changes := map[int64][]release{}
	err := scanRouteRows(ctx, tx, `DELETE FROM v2_entry_scope_member b
 USING v2_dispatch_investigation_member m,jsonb_to_recordset($1::jsonb) x(root_id bigint,origin_host text,user_id bigint,group_id bigint)
 WHERE (m.root_id,m.origin_host,m.user_id,m.group_id)=(x.root_id,x.origin_host,x.user_id,x.group_id)
 AND (b.user_id,b.link_id)=(m.user_id,m.link_id)
 RETURNING b.address_id,b.user_id,b.old_rule_id,m.origin_host`, func(rows *sql.Rows) error {
		var id int64
		var v release
		if err := rows.Scan(&id, &v.user, &v.rule, &v.host); err != nil {
			return err
		}
		changes[id] = append(changes[id], v)
		return nil
	}, detach)
	if err != nil {
		return err
	}
	for _, id := range sortedRouteKeys(changes) {
		config, err := listAddressConfig(ctx, tx, &id)
		if err != nil {
			return err
		}
		if len(config) != 1 {
			return splitEditInvalid("原地址组不存在，请刷新后核对")
		}
		old := config[0]
		next := old
		next.Rules = slices.Clone(old.Rules)
		layout := u.NewAddressLayout(activeRules(old))
		existing, returns := map[int64]int{}, map[string]int{}
		const label = "退组直发"
		for i, r := range old.Rules {
			if r.Enabled != 1 || r.ArchivedAt > 0 || len(r.ExtraNodes) > 0 {
				continue
			}
			existing[r.ID] = i
			if r.Name == label && len(r.MatchUserIDRanges) == 0 {
				returns[u.NormalizeDispatchHost(r.Host)] = i
			}
		}
		slices.SortFunc(changes[id], func(x, y release) int { return cmp.Compare(x.user, y.user) })
		for _, v := range changes[id] {
			if v.host == "" || v.host == "*" || layout.Winner(v.user).ID != 0 {
				return splitEditInvalid("退组后的原入口与当前规则冲突，请先核对成员去向")
			}
			i, ok := existing[v.rule]
			if !ok || u.NormalizeDispatchHost(next.Rules[i].Host) != v.host {
				i, ok = returns[v.host]
				if !ok {
					i = len(next.Rules)
					returns[v.host] = i
					next.Rules = append(next.Rules, NodeAddressRuleRecord{ID: -int64(i + 1), GroupID: id, Name: label, Host: v.host, Enabled: 1, ExtraNodesPosition: "replace"})
				}
			}
			r := &next.Rules[i]
			r.MatchUserIDs = append(r.MatchUserIDs, strconv.FormatInt(v.user, 10))
		}
		if err = writeAddressGroup(ctx, tx, old, &next, &AddressPlan{}); err != nil {
			return err
		}
		saved, err := listAddressConfig(ctx, tx, &id)
		if err != nil {
			return err
		}
		if len(saved) != 1 {
			return splitEditInvalid("无法复核成员退组后的地址")
		}
		var reinstated []NodeAddressRuleRecord
		for _, r := range saved[0].Rules {
			if r.Name == label && r.ID > 0 {
				if _, exists := existing[r.ID]; !exists {
					reinstated = append(reinstated, r)
				}
			}
		}
		if err = restoreRulePaths(ctx, tx, reinstated); err != nil {
			return err
		}
		winners := u.NewAddressLayout(activeRules(saved[0]))
		for _, v := range changes[id] {
			r := winners.Winner(v.user)
			if r.ID <= 0 || u.NormalizeDispatchHost(r.Host) != v.host || len(r.ExtraNodes) > 0 {
				return splitEditInvalid("未恢复退组成员的原入口，已取消变更")
			}
		}
		if err = writeVersion(ctx, tx, old, saved[0], "退组恢复原入口", 0); err != nil {
			return err
		}
	}
	return nil
}
