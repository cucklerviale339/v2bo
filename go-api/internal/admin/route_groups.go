package admin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	u "forest/go-api/internal/user"
)

func validGroupPolicy(value string) bool {
	return value == "smart" || value == "failover" || value == "fixed"
}
func (e *routeEdit) monitorFor(ctx context.Context, host string) (int64, error) {
	var id int64
	err := e.tx.QueryRowContext(ctx, `SELECT coalesce(max(id),0) FROM v2_dispatch_monitor WHERE host=$1 AND NOT deleted`, host).Scan(&id)
	return id, err
}
func (e *routeEdit) checkReservation(host string, existing int64, batchShared bool) {
	shared, cooling := e.resources.occupied(host, existing)
	if cooling {
		e.block(fmt.Sprintf("地址 %s 仍处在回收冷却期", host))
	}
	if shared || batchShared {
		e.warn(fmt.Sprintf("地址 %s 将被多处共用，修改 DNS 会影响其他引用", host))
		if e.actor == 0 || !e.command.Shared {
			e.block("请先确认允许共用该地址")
		}
	}
}

// The legacy release helper checks remaining groups. In scoped mode another
// configured default or global rule can also keep this resource in service.
func (e *routeEdit) coolReleasedGroupHost(ctx context.Context, host string) error {
	if e.resources == nil {
		refs, err := scopedRouteResources(ctx, e.tx, e.pre.state.At)
		if err != nil {
			return err
		}
		e.resources = refs
	}
	for _, ref := range e.resources[routeHealthHost(host)] {
		if !ref.Cooling && ref.Owner <= 0 {
			return nil
		}
	}
	return coolNonPoolEntry(ctx, e.tx, routeHealthHost(host))
}
func (e *routeEdit) checkHost(ctx context.Context, host string, existing int64) error {
	if !addrutil.IsIPOrHostname(host) || len(host) > 253 {
		return errors.New("请输入有效的 IP 或域名")
	}
	c := e.command
	if c.Action == "insider" {
		// Keep reservation and sharing checks without requiring a probe.
		if c.Insider != nil && c.Insider.ID != nil {
			existing = -*c.Insider.ID
		}
		return e.checkHostReservation(ctx, host, existing)
	}
	health, err := e.svc.routeHealth(ctx, e.tx, host, e.pre.state.At)
	if err != nil {
		return err
	}
	e.recordCheckPort(host, health.Port)
	switch health.Status {
	case "unhealthy":
		e.block(fmt.Sprintf("目标 %s 的主检测端口 %d 近期失败，请先排查", host, health.Port))
	case "unknown":
		e.warn(routeHealthWarning)
		if e.actor == 0 || !c.AcceptUnknown || c.Note == "" {
			e.block("入口健康未知，需要人工核实并填写原因")
		}
	}
	// Both addresses are reserved by this maintenance record. Returning or
	// making the current temporary address permanent adds no new reference.
	if existing > 0 && (c.Action == "return" || c.Action == "keep") {
		return nil
	}
	return e.checkHostReservation(ctx, host, existing)
}

func (e *routeEdit) checkHostReservation(ctx context.Context, host string, existing int64) error {
	if e.resources == nil {
		var err error
		e.resources, err = scopedRouteResources(ctx, e.tx, e.pre.state.At)
		if err != nil {
			return err
		}
	}
	e.checkReservation(host, existing, e.command.Action == "host" && len(e.command.Groups) > 1)
	return nil
}

func (e *routeEdit) newGroup(ctx context.Context, role string, parent *RouteGroup) (int64, error) {
	c := e.command
	if c.Address == 0 {
		return 0, errors.New("请选择所属节点范围")
	}
	policy := c.Policy
	if c.Action == "stageCreate" {
		policy = "smart"
	}
	name := c.Name
	var source, root int64
	if parent != nil {
		source = parent.ID
		root = parent.Root
		policy = parent.Policy
		if name == "" {
			name = map[string]string{"ordinary": "观察组", "review": "复核组", "stable": "稳定组", "whitelist": "老实人组"}[role]
		}
	}
	if name == "" {
		return 0, errors.New("请填写分组名称")
	}
	if policy == "" {
		policy = "fixed"
	}
	if !validGroupPolicy(policy) {
		return 0, errors.New("分组策略无效")
	}
	if err := e.checkHost(ctx, c.Host, 0); err != nil {
		return 0, err
	}
	if len(e.result.Blocked) > 0 {
		return 0, nil
	}
	monitor, err := e.monitorFor(ctx, c.Host)
	if err != nil {
		return 0, err
	}
	var id int64
	err = e.tx.QueryRowContext(ctx, `INSERT INTO v2_dispatch_investigation_group
 (root_id,parent_id,name,kind,host,monitor_id,manual_only,epoch_at,created_at,route_scope,lifecycle_role,policy,roster_frozen,address_id,reason)
 VALUES($1,$2,$3,'observation',$4,$5,$6,$7,$7,'business',$8,$9,($8<>'ordinary' OR $9<>'smart'),$10,$11) RETURNING id`, root, source, name, c.Host, monitor, policy == "fixed", e.pre.state.At, role, policy, c.Address, c.Note).Scan(&id)
	if err != nil {
		return 0, err
	}
	if root == 0 {
		if _, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET root_id=id WHERE id=$1`, id); err != nil {
			return 0, err
		}
	}
	e.generated = true
	e.to = c.Host
	e.result.Group = id
	return id, nil
}

func (e *routeEdit) setHost(ctx context.Context, g *RouteGroup, host string, temporary bool) error {
	if g.Host == host {
		if temporary {
			return errors.New("临时地址与当前入口相同")
		}
		return nil
	}
	if err := e.checkHost(ctx, host, g.ID); err != nil {
		return err
	}
	if len(e.result.Blocked) > 0 {
		return nil
	}
	m, err := e.monitorFor(ctx, host)
	if err != nil {
		return err
	}
	e.selectedGroups(g.ID)
	e.from = g.Host
	e.to = host
	if temporary {
		if g.TemporaryHost != "" {
			// A failed temporary host must not force a return to a failed
			// permanent host. Keep the original monitor and maintenance record.
			if e.actor == 0 || g.ReviewAt == 0 {
				return errors.New("仅管理员可在维护中更换临时入口")
			}
			res, err := e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET
 temporary_host=$2,temporary_monitor_id=$3,generation=generation+1,revision=revision+1,
 epoch_at=$4,ready_at=0,config_key='',normal_since=0,normal_checkpoints='{}',
 reason='已更换临时入口，保留常用入口和成员归属'
 WHERE id=$1 AND active AND temporary_host=$5 AND host=$6 AND address_id=$7
 AND EXISTS(SELECT FROM v2_entry_maintenance m WHERE m.group_id=$1 AND m.host=$6)`,
				g.ID, host, m, e.pre.state.At, g.TemporaryHost, g.NormalHost, g.Address)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.New("临时入口或维护记录已变化，请刷新核对")
			}
			return e.coolReleasedGroupHost(ctx, g.TemporaryHost)
		}
		return activateTemporary(ctx, e.tx, g.ID, host, m, e.pre.state.At)
	}
	if err = changeEntryHost(ctx, e.tx, g.ID, host, m, e.pre.state.At, e.command.Note); err != nil {
		return err
	}
	if g.Host != host {
		return e.coolReleasedGroupHost(ctx, g.Host)
	}
	return nil
}

func (e *routeEdit) hold(ctx context.Context, g *RouteGroup, host string) error {
	c := e.command
	if c.Note == "" || c.Hours < 1 || c.Hours > 168 {
		return errors.New("请填写维护原因和 1 到 168 小时的复核时间")
	}
	if g.ReviewAt != 0 || g.TemporaryHost != "" {
		if e.actor == 0 || c.Action != "temporary" || host == "" || g.ReviewAt == 0 {
			return errors.New("该组正在维护，需要管理员核对当前入口")
		}
		if normRouteHost(host) == normRouteHost(g.NormalHost) {
			return errors.New("临时入口不能与常用入口相同，要结束维护请使用回切")
		}
		if err := e.setHost(ctx, g, host, true); err != nil || len(e.result.Blocked) > 0 {
			return err
		}
		// The original actor, start, source incident, address and snapshot
		// stay intact. The audit records this operator and both destinations.
		res, err := e.tx.ExecContext(ctx, `UPDATE v2_entry_maintenance SET review_at=$2,note=$3
 WHERE group_id=$1 AND review_at=$4 AND host=$5`, g.ID, e.pre.state.At+3600*c.Hours, c.Note, g.ReviewAt, g.NormalHost)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("维护记录已变化，请重新核对")
		}
		e.warn("本次仅更换临时入口并更新复核时间，保留原常用入口、原始维护记录和成员分配")
		return nil
	}
	_, err := e.tx.ExecContext(ctx, `INSERT INTO v2_entry_maintenance(group_id,actor,host,monitor_id,original,started_at,review_at,note) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, g.ID, e.actor, g.NormalHost, g.Monitor, entryJSON(g), e.pre.state.At, e.pre.state.At+3600*c.Hours, c.Note)
	if err != nil {
		return err
	}
	if host != "" {
		return e.setHost(ctx, g, host, true)
	}
	_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1,reason=$2 WHERE id=$1`, g.ID, c.Note)
	return err
}
func (e *routeEdit) canArchive(ctx context.Context, g *RouteGroup) error {
	if e.pre.scopes[g.Address].ReceiveGroup == g.ID {
		return errors.New("此组仍为自动接收目标，请先调整接收设置")
	}
	var used bool
	err := e.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_assignment WHERE group_id=$1)
 OR EXISTS(SELECT FROM v2_entry_maintenance WHERE group_id=$1)
 OR EXISTS(SELECT FROM v2_entry_change c WHERE c.routing_epoch=$2 AND c.closed_at=0 AND (c.marked_at>0 OR c.command='split') AND (c.group_id=$1 OR EXISTS(SELECT FROM v2_entry_change_member m WHERE m.change_id=c.id AND m.restored_by=0 AND $1 IN(m.previous_group,m.following_group))))`, g.ID, e.pre.state.Epoch).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return fmt.Errorf("分组 #%d 仍有成员、维护或未处理事件，不能归档", g.ID)
	}
	return nil
}
func (e *routeEdit) archive(ctx context.Context, g *RouteGroup) error {
	if err := e.canArchive(ctx, g); err != nil {
		return err
	}
	_, err := e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET active=false,revision=revision+1,reason='成员已交接，分组归档' WHERE id=$1 AND active`, g.ID)
	if err != nil {
		return err
	}
	return e.coolReleasedGroupHost(ctx, g.Host)
}
func (e *routeEdit) groupAction(ctx context.Context) error {
	c := e.command
	ids := slices.Clone(c.Groups)
	if c.Group > 0 && !slices.Contains(ids, c.Group) {
		ids = append(ids, c.Group)
	}
	if c.Action == "host" {
		e.command.Groups = ids
	}
	if len(ids) == 0 || len(ids) > 1 && (c.Action != "host" && c.Action != "archive") {
		return errors.New("请选择对应的分组")
	}
	e.result.Group = ids[0]
	changed := false
	for _, id := range ids {
		g, err := e.group(id, true)
		if err != nil {
			return err
		}
		if g.Role == "feedback" && c.Action != "host" && c.Action != "rename" {
			return errors.New("手动反馈组仅支持改名、换址、名单管理及删除空组")
		}
		switch c.Action {
		case "hold", "archive", "host", "policy":
			if g.ReviewAt != 0 || g.TemporaryHost != "" {
				return fmt.Errorf("请先完成分组 #%d 的维护", id)
			}
		case "extend", "keep", "resume", "return":
			if g.ReviewAt == 0 {
				return errors.New("该组未处于维护状态")
			}
		}
		switch c.Action {
		case "host":
			if g.Host == c.Host {
				continue
			}
			changed = true
			if err = e.setHost(ctx, g, c.Host, false); err != nil {
				return err
			}
		case "archive":
			if err = e.archive(ctx, g); err != nil {
				return err
			}
		case "hold":
			return e.hold(ctx, g, "")
		case "temporary":
			if c.Host == "" {
				return errors.New("请填写临时入口")
			}
			return e.hold(ctx, g, c.Host)
		case "extend":
			if c.Hours < 1 || c.Hours > 168 || c.Note == "" {
				return errors.New("请填写延期原因和时长")
			}
			_, err = e.tx.ExecContext(ctx, `UPDATE v2_entry_maintenance SET review_at=greatest(review_at,$2)+$3,note=$4 WHERE group_id=$1`, id, e.pre.state.At, c.Hours*3600, c.Note)
		case "return", "keep", "resume":
			if c.Action == "resume" && g.TemporaryHost != "" {
				return errors.New("请先回切或把临时地址设为常用")
			}
			if c.Action != "resume" && g.TemporaryHost == "" {
				return errors.New("当前没有临时地址")
			}
			if c.Action == "return" {
				if err = e.setHost(ctx, g, g.NormalHost, false); err != nil {
					return err
				}
			}
			if c.Action == "keep" {
				if err = e.checkHost(ctx, g.TemporaryHost, g.ID); err != nil {
					return err
				}
				_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET host=temporary_host,monitor_id=temporary_monitor_id,temporary_host='',temporary_monitor_id=0,revision=revision+1 WHERE id=$1`, id)
				if err == nil {
					err = e.coolReleasedGroupHost(ctx, g.NormalHost)
				}
			}
			if err != nil {
				return err
			}
			if _, err = e.tx.ExecContext(ctx, `DELETE FROM v2_entry_maintenance WHERE group_id=$1`, id); err != nil {
				return err
			}
			_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET revision=revision+1,epoch_at=$2,normal_since=0,normal_checkpoints='{}',reason='已结束维护' WHERE id=$1`, id, e.pre.state.At)
		case "rename":
			if strings.TrimSpace(c.Name) == "" {
				return errors.New("分组名称不能为空")
			}
			_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET name=$1,revision=revision+1 WHERE id=$2`, c.Name, id)
		case "policy":
			if !validGroupPolicy(c.Policy) {
				return errors.New("分组策略无效")
			}
			if c.Policy == g.Policy {
				return errors.New("当前分组策略没有变化")
			}
			if e.pre.scopes[g.Address].ReceiveGroup == g.ID && c.Policy != "smart" {
				return errors.New("请先解除自动接收新用户设置")
			}
			_, err = e.tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_group SET policy=$2,manual_only=$3,revision=revision+1,epoch_at=$4,normal_since=0,normal_checkpoints='{}' WHERE id=$1`, id, c.Policy, c.Policy == "fixed", e.pre.state.At)
		}
		if err != nil {
			return err
		}
	}
	if c.Action == "host" && !changed {
		return errors.New("当前入口没有变化")
	}
	return nil
}

func (e *routeEdit) groupUses(ctx context.Context, id int64) (bool, error) {
	var used bool
	err := e.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_change WHERE routing_epoch=$1 AND closed_at=0 AND group_id=$2 AND marked_at>0)`, e.pre.state.Epoch, id).Scan(&used)
	return used, err
}

func normRouteHost(v string) string { return u.NormalizeDispatchHost(strings.TrimSpace(v)) }
