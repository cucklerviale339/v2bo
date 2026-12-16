package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"forest/go-api/internal/platform/postgres"
)

// Same shape as editableFeedbackRoster, independent of site, name and ID.
// Only an active manual roster survives conversion at address zero.
const routeFeedbackSQL = `(g.address_id=0 AND g.route_scope='global' AND
 g.lifecycle_role='ordinary' AND g.kind<>'confirmed' AND g.manual_only AND g.roster_frozen AND g.policy='fixed')`

func (e *routeEdit) feedbackEdit() bool {
	switch e.command.Action {
	case "feedbackAdd", "feedbackRemove":
		return true
	case "host":
		return e.command.Address == 0
	}
	return false
}

func (e *routeEdit) feedbackAction(ctx context.Context) error {
	c := e.command
	if e.actor <= 0 || c.Address != 0 || len(c.Groups)+len(c.Nodes) > 0 || c.Event != 0 || c.Target != 0 || c.Policy != "" || c.Insider != nil || c.Server != nil || c.Enabled || c.Hours != 0 {
		return errors.New("请单独操作手动反馈名单，不可附带范围或其他操作")
	}
	if c.Action == "feedbackCreate" {
		if c.Name == "" || c.Group != 0 || len(c.Users) != 0 {
			return errors.New("请填写反馈组名称及入口，建组后再添加成员")
		}
		if err := e.checkHost(ctx, c.Host, 0, 0, nil); err != nil || len(e.result.Blocked) > 0 {
			return err
		}
		monitor, err := e.monitorFor(ctx, c.Host)
		if err != nil {
			return err
		}
		err = e.tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group
   (root_id,parent_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,route_scope,lifecycle_role,policy,roster_frozen,address_id,reason)
   VALUES(0,0,$1,'observation',$2,$3,true,$4,$4,'global','ordinary','fixed',true,0,$5) RETURNING id`, c.Name, c.Host, monitor, e.pre.state.At, c.Note).Scan(&e.result.Group)
		if err != nil {
			return err
		}
		e.generated = true
		e.to = c.Host
		_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, e.result.Group)
		return err
	}
	g, err := e.group(c.Group, false)
	if err != nil {
		return err
	}
	if g.Role != "feedback" || len(c.Users) == 0 || len(c.Users) > 20000 || c.Host != "" || c.Name != "" {
		return errors.New("请选择手动反馈组及 1 至 20,000 名成员")
	}
	adding := c.Action == "feedbackAdd"
	target := int64(0)
	if adding {
		target = g.ID
		e.to = g.Host
		e.from = "各节点原归属"
	} else {
		e.from = g.Host
		e.to = "各节点当前归属或默认地址"
	}
	for _, uid := range c.Users {
		if _, ok := e.pre.users[uid]; !ok {
			e.skip(uid, "conflict", "账号不存在，请重新核对")
			continue
		}
		old := e.pre.links[routeKey{0, uid}].group
		if old == g.ID && adding {
			e.skip(uid, "skipped", "已在此反馈组")
			continue
		}
		if !adding && old != g.ID || adding && old != 0 {
			reason := "已不在此反馈组"
			if old != 0 {
				reason = fmt.Sprintf("已在反馈组 #%d，请先移出原反馈组", old)
			}
			e.skip(uid, "conflict", reason)
			continue
		}
		e.moves[uid] = target
		e.selected[uid] = true
	}
	if len(e.moves) == 0 {
		return nil
	}
	ids := sortedRouteKeys(e.moves)
	var locked int64
	if err := e.tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT id FROM v2_user WHERE id=ANY($1::bigint[]) ORDER BY id FOR SHARE) l`, ids).Scan(&locked); err != nil {
		return err
	}
	if locked != int64(len(ids)) {
		return errors.New("成员账号已变化，请重新选择")
	}
	var res sql.Result
	if adding {
		if g.Total+len(ids) > 20000 {
			return errors.New("手动反馈组最多容纳 20,000 名成员")
		}
		var held bool
		if err = e.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_assignment a
   JOIN v2_entry_maintenance h ON h.group_id=a.group_id WHERE a.user_id=ANY($1::bigint[]))`, ids).Scan(&held); err != nil {
			return err
		}
		if held {
			return errors.New("成员关联的业务组正在维护，请先核对原组")
		}
		res, err = e.tx.ExecContext(ctx, `INSERT INTO v2_entry_feedback_member(user_id,group_id,updated_at)
    SELECT uid,$2,$3 FROM unnest($1::bigint[]) AS x(uid) ON CONFLICT DO NOTHING`, ids, g.ID, e.pre.state.At)
	} else {
		res, err = e.tx.ExecContext(ctx, `DELETE FROM v2_entry_feedback_member WHERE group_id=$1 AND user_id=ANY($2::bigint[])`, g.ID, ids)
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != locked {
		return errors.New("反馈名单已变更，请重新预览")
	}
	// Preserve both the scope membership and its incident-recovery version.
	// Only post-release receipts may start another observation window.
	if !adding {
		// A qualification in the exact second of the release is still an old
		// reception event. Never let it override the reviewed restoration.
		if _, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_first_qualification SET cancelled=true
   WHERE epoch=$1 AND user_id=ANY($2::bigint[]) AND NOT cancelled`, e.pre.state.Epoch, ids); err != nil {
			return err
		}
		if _, err = e.tx.ExecContext(ctx, `INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at)
   SELECT uid,$2 FROM unnest($1::bigint[]) AS x(uid)
   ON CONFLICT(user_id) DO UPDATE SET changed_at=greatest(v2_entry_eligibility_cutoff.changed_at,EXCLUDED.changed_at)`, ids, e.pre.state.At); err != nil {
			return err
		}
	}
	_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1 WHERE id=$1`, g.ID)
	return err
}

// A manual transfer is a separately reviewed decision. Neither a normal move
// nor the promotion worker can call it as a way around its own restrictions.
func (e *routeEdit) checkStageTransfer(ctx context.Context, to *RouteGroup) error {
	c := e.command
	if e.actor <= 0 || c.Note == "" || c.Group == 0 || c.Group == to.ID || (to.Role != "stable" && to.Role != "whitelist") || to.Kind == "confirmed" {
		return errors.New("请指定当前来源组、同范围的稳定组或老实人组并填写人工调整原因")
	}
	from, err := e.group(c.Group, false)
	if err != nil {
		return err
	}
	if from.Kind == "confirmed" || from.Role == "review" {
		return errors.New("已确认或待复核的成员不能直接转入阶段组")
	}
	for _, id := range []int64{from.ID, to.ID} {
		if busy, err := e.groupUses(ctx, id); err != nil {
			return err
		} else if busy {
			return errors.New("先处理未结故障")
		}
	}
	issue, err := postgres.ReadDispatchRiskHistoryIssue(ctx, e.tx)
	if err != nil {
		return err
	}
	if issue != nil {
		return fmt.Errorf("筛选历史事件 #%d 待复核，暂不调整成员阶段", issue.EventID)
	}
	var blocked bool
	if err = e.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM unnest($1::bigint[]) AS m(user_id)
  WHERE NOT (`+autoUnrestricted+`) OR `+investigationRiskBlocked+`)`, c.Users).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return errors.New("存在手动反馈、已确认限制或待核对的成员，请先处理")
	}
	for _, uid := range c.Users {
		if e.pre.links[routeKey{c.Address, uid}].group != from.ID {
			return fmt.Errorf("用户 #%d 不属于指定的来源组", uid)
		}
	}
	e.warn("本次按人工判断调整阶段，不计作自动晋级。其他节点范围保持原归属")
	return nil
}
