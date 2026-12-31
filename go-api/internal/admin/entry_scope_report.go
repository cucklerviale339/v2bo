package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	u "forest/go-api/internal/user"
)

// A participant can have one underlying assignment and a temporary override.
// Count the final result once and expose the underlying owner separately.
type addressScopeSummary struct {
	Migration                                  scopeEvidence
	Bound, Valid, Assigned, Overridden, Hidden int
	FallbackValid, FallbackAccounts            int
	DirectRules, FallbackRules                 int
}

func memberUsesBinding(m u.AddressMember) bool {
	if m.BoundGroup == 0 {
		return false
	}
	for _, r := range m.Routes {
		if r.GroupID == m.BoundGroup && r.Source == "业务分组" {
			return true
		}
	}
	return false
}

func loadAddressScopeSummary(ctx context.Context, tx *sql.Tx, id int64, out *AddressReport) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT evidence FROM v2_entry_scope WHERE address_id=$1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Build every drill-down count from the exact same visible members. The
	// masked underlying relation stays in the database for future restoration.
	var summary addressScopeSummary
	if err = json.Unmarshal(raw, &summary.Migration); err != nil {
		return err
	}
	summary.Migration.Before, summary.Migration.After, summary.Migration.Membership, summary.Migration.Backup = "", "", "", ""
	for _, st := range out.Rules {
		if st.Direct > 0 {
			summary.DirectRules++
		} else {
			summary.FallbackRules++
		}
		summary.FallbackAccounts += st.Accounts - st.Direct
	}
	for _, m := range out.All {
		if matchesView(m, "回退用户", nil) {
			summary.FallbackValid++
		}
		if m.BoundGroup == 0 {
			continue
		}
		summary.Bound++
		if !m.Valid || m.Outside {
			continue
		}
		summary.Valid++
		switch {
		case len(m.Routes) == 0:
			summary.Hidden++
		case memberUsesBinding(m):
			summary.Assigned++
		default:
			summary.Overridden++
		}
	}
	out.Scope = &summary
	return nil
}

// A rule restore or edit may not silently replace a binding. Direct changes
// to member assignments go through the existing allocation preview.
func checkScopeChange(ctx context.Context, tx *sql.Tx, old, next NodeAddressGroupRecord, p *AddressPlan) (map[int64]int64, error) {
	bound, err := u.ScopeGroups(ctx, tx, old.ID)
	if err != nil {
		return nil, err
	}
	if next.ID == 0 {
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM v2_entry_scope WHERE address_id=$1)", old.ID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			p.Blocked = append(p.Blocked, "该地址组仍保留成员归属和迁移记录，请先处理关联分配")
		}
		return bound, nil
	}
	layout := u.NewAddressLayout(activeRules(next))
	collisions := 0
	for id := range bound {
		// Draft IDs are negative until the new rules are persisted.
		if layout.Winner(id).ID != 0 {
			collisions++
		}
	}
	if collisions > 0 {
		p.Blocked = append(p.Blocked, fmt.Sprintf("所选范围内有 %d 个账号已由分组管理。请从范围中移除这些账号，或在分配详情中转组", collisions))
	}
	// A masked account may see no immediate route change even when its
	// fallback has disappeared. Include it in the review before any write.
	if len(p.Changes) > 0 && len(p.Blocked) == 0 {
		ids, valid, err := addressAccounts(ctx, tx)
		if err != nil {
			return nil, err
		}
		excluded, err := u.AddressExclusions(ctx, tx)
		if err != nil {
			return nil, err
		}
		protected := false
		previous := u.NewAddressLayout(activeRules(old))
		lost, eligible := 0, 0
		for _, uid := range ids {
			if bound[uid] > 0 {
				continue
			}
			before := previous.Winner(uid)
			if before.ID == 0 || before.Host == "" || len(before.ExtraNodes) > 0 {
				continue
			}
			after := layout.Winner(uid)
			if after.ID != 0 && len(after.ExtraNodes) == 0 && u.NormalizeDispatchHost(before.Host) == u.NormalizeDispatchHost(after.Host) {
				continue
			}
			if excluded(uid) {
				protected = true
				continue
			}
			lost++
			if _, ok := slices.BinarySearch(valid, uid); ok {
				eligible++
			}
		}
		if lost > 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("%d 个账号的直发或回退地址将改变，其中 %d 人订阅有效。当前被覆盖的用户可能在解除覆盖后才受影响", lost, eligible))
		}
		if protected {
			p.Warnings = append(p.Warnings, "另有受保护的回退配置会改变，未计入可见账号。请核对覆盖解除后的去向")
		}
	}
	if len(bound) > 0 && (old.Enabled != next.Enabled || old.FixedHost != next.FixedHost) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("本次变更涉及 %d 条成员归属记录，含无效订阅及被覆盖的配置", len(bound)))
	}
	return bound, nil
}
