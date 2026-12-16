package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

func (e *routeEdit) skip(uid int64, bucket, reason string) {
	e.notes[uid] = RouteImpact{User: uid, Bucket: bucket, Reason: reason, Nodes: []string{}}
}
func (e *routeEdit) memberAction(ctx context.Context) error {
	c := e.command
	if c.Address == 0 && !(c.Action == "mark" || c.Action == "dismiss" || c.Action == "restore") {
		return errors.New("请选择节点范围")
	}
	if c.Action == "restore" || c.Action == "mark" || c.Action == "dismiss" {
		return e.planRecovery(ctx)
	}
	var targets []*RouteGroup
	var err error
	target := c.Target
	switch c.Action {
	case "merge":
		g, err := e.group(c.Target, false)
		if err != nil {
			return err
		}
		if len(c.Groups) == 0 || len(c.Users) > 0 {
			return errors.New("请选择要合并的整个来源分组")
		}
		e.result.Group = g.ID
		e.to = g.Host
		for _, id := range c.Groups {
			if id == g.ID {
				continue
			}
			a, err := e.group(id, false)
			if err != nil {
				return err
			}
			if a.Role != g.Role || a.Policy != g.Policy || a.Kind == "confirmed" || g.Kind == "confirmed" {
				return errors.New("策略、观察阶段或确认状态不兼容，可以改用批量换址")
			}
			if a.Total == 0 {
				return fmt.Errorf("分组 #%d 已空，可单独删除空组", id)
			}
			targets = append(targets, a)
			for k, v := range e.pre.links {
				if v.group == id {
					e.moves[k.user] = g.ID
				}
			}
		}
		e.warn("合并后来源组会归档。可在记录中查到原名单，若需撤回须人工重新分配")
		if len(targets) == 0 {
			return errors.New("请在保留组之外选择合并来源")
		}
		if c.Host != "" && c.Host != g.Host {
			if err = e.setHost(ctx, g, c.Host, false); err != nil {
				return err
			}
		}
	case "create":
		target, err = e.newGroup(ctx, "ordinary", nil)
	case "promote", "split":
		if len(c.Users) == 0 {
			return errors.New("请选择需迁出的成员")
		}
		if c.Action == "promote" && e.actor != 0 {
			return errors.New("晋级仅允许由观察策略发起")
		}
		a, err := e.group(c.Group, false)
		if err != nil {
			return err
		}
		if a.Kind == "confirmed" {
			return errors.New("确认名单须单独处理")
		}
		if busy, err := e.groupUses(ctx, a.ID); err != nil {
			return err
		} else if busy {
			return errors.New("先处理未结故障")
		}
		role := "ordinary"
		if c.Action == "promote" {
			role = c.Policy
			if role != "stable" && role != "whitelist" {
				return errors.New("晋级阶段无效")
			}
		}
		if a.Role == "whitelist" && c.Action == "split" {
			role = "review"
		}
		target, err = e.newGroup(ctx, role, a)
		if err != nil {
			return err
		}
		if e.actor == 0 && c.Action == "split" {
			if c.ReserveHost == "" || c.ReserveHost == c.Host {
				return errors.New("细分时必须为原成员保留独立的健康入口")
			}
			if len(e.result.Blocked) == 0 {
				if err = e.hold(ctx, a, c.ReserveHost); err != nil {
					return err
				}
			}
		}
	case "move", "stageMove":
		if len(c.Users) == 0 {
			return errors.New("请选择需要分配的成员")
		}
		g, err := e.group(c.Target, false)
		if err != nil {
			return err
		}
		if g.Kind == "confirmed" {
			return errors.New("转组不能用于新增已确认身份")
		}
		if c.Action == "stageMove" {
			if err = e.checkStageTransfer(ctx, g); err != nil {
				return err
			}
		} else if e.actor != 0 && g.Role != "ordinary" {
			return errors.New("稳定组或老实人组请使用单独的阶段调整并核对来源")
		}
		target = g.ID
		e.result.Group = g.ID
		e.to = g.Host
	case "release":
		if len(c.Users) == 0 {
			return errors.New("请选择要解除分配的用户")
		}
		target = 0
		e.to = "节点默认"
	default:
		return errors.New("成员操作无效")
	}
	if err != nil || len(e.result.Blocked) > 0 {
		return err
	}
	for _, uid := range c.Users {
		if _, ok := e.pre.users[uid]; !ok {
			e.skip(uid, "skipped", "用户不存在")
			continue
		}
		a := e.pre.links[routeKey{c.Address, uid}]
		if a.group == target {
			e.skip(uid, "skipped", "已在目标位置")
			continue
		}
		if c.Group > 0 && a.group != c.Group {
			e.skip(uid, "conflict", "当前来源组与选择时不同")
			continue
		}
		if a.group > 0 {
			g, err := e.group(a.group, false)
			if err != nil {
				return err
			}
			if c.Action == "create" || c.Action == "move" {
				e.warn("包含已有其他归属的成员，确认后将移出原组")
			}
			if c.Action == "move" && e.actor == 0 && c.Group == 0 {
				return errors.New("新人已分配，自动接收已取消")
			}
			if g.Kind == "confirmed" {
				e.warn("移出已确认分组不会解除独立节点访问限制")
			}
			if e.from == "" {
				e.from = g.Host
			} else if e.from != g.Host {
				e.from = "多个分组"
			}
		}
		e.moves[uid] = target
	}
	if err = e.writeMoves(ctx); err != nil {
		return err
	}
	for _, g := range targets {
		if err = e.archive(ctx, g); err != nil {
			return err
		}
	}
	return nil
}

func (e *routeEdit) writeMoves(ctx context.Context) error {
	if len(e.moves) == 0 {
		return nil
	}
	type link struct {
		User    int64 `json:"uid"`
		Group   int64 `json:"gid"`
		Version int64 `json:"version"`
	}
	raw := make([]link, 0, len(e.moves))
	groups := map[int64]bool{}
	for _, id := range sortedRouteKeys(e.moves) {
		target := e.moves[id]
		before := e.pre.links[routeKey{e.command.Address, id}]
		if before.defaults != "" && target > 0 {
			e.warn("含按节点条件生效的成员，转组后仍保留原条件。解除分配会清除该条件")
		}
		if before.group > 0 {
			groups[before.group] = true
		}
		if target > 0 {
			groups[target] = true
		}
		raw = append(raw, link{id, target, before.version})
		e.selected[id] = true
	}
	// Prevent a user deletion or identity replacement racing this transaction.
	var locked int64
	if err := e.tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT id FROM v2_user WHERE id=ANY($1::bigint[]) ORDER BY id FOR SHARE) l`, sortedRouteKeys(e.moves)).Scan(&locked); err != nil {
		return err
	}
	if locked != int64(len(e.moves)) {
		return errors.New("成员账号已变化，请重新选择")
	}
	source := "manual"
	if e.actor == 0 {
		source = "auto"
	}
	if e.command.Action == "restore" {
		source = "restore"
	}
	res, err := e.tx.ExecContext(ctx, `INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
  SELECT $1,x.uid,nullif(x.gid,0),$2,$3 FROM jsonb_to_recordset($4) x(uid bigint,gid bigint,version bigint)
  ON CONFLICT(address_id,user_id) DO UPDATE SET group_id=excluded.group_id,updated_at=excluded.updated_at,source=excluded.source,
  default_hosts=CASE WHEN excluded.group_id IS NULL THEN '' ELSE v2_entry_assignment.default_hosts END
  WHERE v2_entry_assignment.group_id IS DISTINCT FROM excluded.group_id`, e.command.Address, e.pre.state.At, source, entryJSON(raw))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != locked {
		return errors.New("成员已发生变化，请重新核对名单")
	}
	_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=ANY($1::bigint[])`, sortedRouteKeys(groups))
	return err
}

type routeRecovery struct {
	change, previous, following, oldVersion, newVersion int64
	action                                              string
	actor, restored, closed, sourceEvent                int64
}

func (e *routeEdit) planRecovery(ctx context.Context) error {
	c := e.command
	record, err := readRouteChange(ctx, e.tx, e.pre.state, c.Event)
	if err != nil {
		return err
	}
	ev := record.Change
	if c.Event <= 0 || ev.Closed != 0 || ev.At <= 0 || ev.Address == 0 || c.Address != 0 && c.Address != ev.Address {
		return errors.New("事件已结束或不属于当前范围")
	}
	e.command.Address = ev.Address
	e.result.Address = ev.Address
	e.result.Group = ev.Group
	if c.Note == "" {
		return errors.New("请填写本次处理原因")
	}
	switch c.Action {
	case "mark":
		if ev.Marked != 0 || !ev.Recoverable && ev.Action != "temporary" {
			return errors.New("事件不需要重复标记")
		}
		_, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_change SET marked_at=$2 WHERE id=$1`, ev.ID, e.pre.state.At)
		return err
	case "dismiss":
		_, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_change SET closed_at=$2 WHERE id=$1`, ev.ID, e.pre.state.At)
		return err
	}
	if !ev.Recoverable {
		return errors.New("此记录没有可撤销的成员变化")
	}
	if ev.Action == "split" && ev.Marked == 0 {
		return errors.New("请先将该事件标记为服务器故障，再恢复分配")
	}
	selected := map[int64]bool{}
	for _, id := range c.Users {
		selected[id] = true
	}
	chains := map[int64][]routeRecovery{}
	err = scanRouteRows(ctx, e.tx, `SELECT m.user_id,m.change_id,m.previous_group,m.following_group,m.previous_version,m.following_version,c.command,c.actor,m.restored_by,c.closed_at,c.source_event
 FROM v2_entry_change_member m JOIN v2_entry_change c ON c.id=m.change_id WHERE c.routing_epoch=$1 AND m.address_id=$2 AND m.change_id>=$3
 AND EXISTS(SELECT FROM v2_entry_change_member f WHERE f.change_id=$3 AND f.user_id=m.user_id AND f.address_id=m.address_id)
 ORDER BY m.user_id,m.change_id`, func(row *sql.Rows) error {
		var id int64
		var r routeRecovery
		if err := row.Scan(&id, &r.change, &r.previous, &r.following, &r.oldVersion, &r.newVersion, &r.action, &r.actor, &r.restored, &r.closed, &r.sourceEvent); err != nil {
			return err
		}
		if len(c.Users) == 0 || selected[id] {
			chains[id] = append(chains[id], r)
		}
		return nil
	}, e.pre.state.Epoch, ev.Address, c.Event)
	if err != nil {
		return err
	}
	for id := range selected {
		if len(chains[id]) == 0 {
			return fmt.Errorf("用户 #%d 不在该事件变更名单中", id)
		}
	}
	for uid, chain := range chains {
		first := chain[0]
		if first.restored != 0 {
			e.skip(uid, "skipped", "此前已恢复")
			continue
		}
		a := e.pre.links[routeKey{ev.Address, uid}]
		reason := validateRouteChain(chain, a, c.Event)
		if reason == "" && first.previous != 0 {
			g := e.pre.groups[first.previous]
			if g == nil || !g.Active || g.Address != ev.Address {
				reason = "原组已删除、已归档或范围不同，请人工指定去向"
			} else if g.TemporaryHost != "" || g.ReviewAt > 0 {
				reason = "原组正在临时保通，请先复核"
			}
		}
		if reason == "" && a.group != 0 {
			if g := e.pre.groups[a.group]; g == nil || g.ReviewAt > 0 || g.TemporaryHost != "" {
				reason = "当前组仍在维护，先完成入口复核"
			}
		}
		if reason != "" {
			e.skip(uid, "conflict", reason)
			continue
		}
		e.moves[uid] = first.previous
		for _, part := range chain {
			if part.action != "restore" && part.restored == 0 {
				e.restored[part.change] = append(e.restored[part.change], uid)
			}
		}
	}
	if len(chains) == 0 {
		return errors.New("缺少当时的成员快照，无法推断恢复名单")
	}
	e.warn("恢复只移动事件中的成员，使用目标组当前入口，不修改 DNS 或成员权限")
	return e.writeMoves(ctx)
}

// Each member may have been restored separately. Collapse an inverse only
// when the IDs, relation versions and the original destination all agree.
// Never turn an unverified manual reassignment into an automatic rollback.
func validateRouteChain(chain []routeRecovery, current routeAssignment, event int64) string {
	if len(chain) == 0 || chain[0].change != event {
		return "缺少原始关系"
	}
	open := make([]routeRecovery, 0, len(chain))
	for i, part := range chain {
		if i > 0 {
			prev := chain[i-1]
			if part.change <= prev.change || part.oldVersion != prev.newVersion || part.previous != prev.following {
				return "事件链不连续，需人工复核"
			}
		}
		if part.action != "restore" {
			open = append(open, part)
			continue
		}
		start := len(open)
		for start > 0 && open[start-1].restored == part.change {
			start--
		}
		if start == 0 || start == len(open) || open[start].change != part.sourceEvent || open[start].previous != part.following {
			return "后续恢复记录不完整，需人工复核"
		}
		for _, undone := range open[start:] {
			if !slices.Contains([]string{"split", "promote", "move"}, undone.action) || (undone.action == "move" && undone.actor != 0) {
				return "事件之后已独立处理，保留后续决定"
			}
		}
		open = open[:start]
	}
	for _, part := range open[1:] {
		if part.actor != 0 || !slices.Contains([]string{"split", "promote", "move"}, part.action) || part.closed != 0 || part.restored != 0 {
			return "事件之后已独立处理，保留后续决定"
		}
	}
	last := chain[len(chain)-1]
	if last.newVersion != current.version || last.following != current.group {
		return "当前关系与事件不符"
	}
	if current.group == chain[0].previous {
		return "已回到原组，保留现状"
	}
	return ""
}
