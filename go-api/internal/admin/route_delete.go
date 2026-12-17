package admin

import (
	"context"
	"errors"
	"fmt"
)

// RouteDeletedGroup is the immutable pre-delete description shown at preview
// and stored in the same change as the request hash. It cannot be reassigned.
type RouteDeletedGroup struct {
	ID         int64  `json:"id"`
	Address    int64  `json:"address"`
	Active     bool   `json:"active"`
	Name       string `json:"name"`
	Host       string `json:"host"`
	Root       int64  `json:"root"`
	Parent     int64  `json:"parent"`
	Role       string `json:"role"`
	Kind       string `json:"kind"`
	Policy     string `json:"policy"`
	Revision   int64  `json:"revision"`
	Generation int64  `json:"generation"`
	Monitor    int64  `json:"monitor_id"`
}

func (e *routeEdit) deleteEmpty(ctx context.Context) error {
	c := e.command
	if e.actor <= 0 || c.Address < 0 || len(c.Groups) == 0 || c.Group != 0 || c.Target != 0 ||
		len(c.Users) != 0 || len(c.Nodes) != 0 || c.Event != 0 || c.Insider != nil || c.Server != nil ||
		c.Host != "" || c.Name != "" || c.Policy != "" || c.Hours != 0 || c.Enabled || c.Shared {
		return errors.New("删除空组必须明确选择一个节点范围及该范围内的分组，不可附带其他操作")
	}
	hosts := map[string]bool{}
	for _, id := range c.Groups {
		// Previous versions only offered archive. Those empty groups can
		// be removed without reactivating them or re-reserving the host.
		g := e.pre.groups[id]
		if g == nil || g.Address != c.Address {
			return fmt.Errorf("分组 #%d 不存在或不属于此节点范围", id)
		}
		if g.ReviewAt != 0 || g.TemporaryHost != "" {
			return fmt.Errorf("分组 #%d 正在维护，请先处理维护或临时切换", id)
		}
		// Total counts every assignment, including expired, hidden and
		// overridden users, independent of the current receipt window.
		if g.Total != 0 {
			return fmt.Errorf("分组 #%d 仍有 %d 名在册成员，不能删除", id, g.Total)
		}
		if c.Address > 0 && e.pre.scopes[c.Address].ReceiveGroup == id {
			return fmt.Errorf("分组 #%d 仍为自动接收目标，请先调整接收设置", id)
		}
		e.result.DeletedGroups = append(e.result.DeletedGroups, RouteDeletedGroup{
			ID: id, Address: g.Address, Active: g.Active, Name: g.Name, Host: g.Host, Root: g.Root, Parent: g.Parent,
			Role: g.Role, Kind: g.Kind, Policy: g.Policy, Revision: g.Revision,
			Generation: g.Generation, Monitor: g.Monitor,
		})
		if g.Active && g.Host != "" {
			hosts[g.Host] = true
		}
	}
	if len(c.Groups) == 1 {
		e.result.Group = c.Groups[0]
	}
	// Protect both sides of unresolved splits and marked events. A temporary
	// change is still pending until reviewed, even if its maintenance row was
	// lost. Returning or keeping the host can leave its history open.
	var pending int64
	err := e.tx.QueryRowContext(ctx, `WITH events AS (
 SELECT c.id,c.group_id FROM v2_entry_change c WHERE c.routing_epoch=$2 AND c.closed_at=0
 AND (c.marked_at>0 OR c.command='split' OR (c.command='temporary' AND NOT EXISTS(
  SELECT FROM v2_entry_change x WHERE x.routing_epoch=c.routing_epoch AND x.address_id=c.address_id
  AND x.group_id=c.group_id AND x.id>c.id AND x.command IN('return','keep'))))
 ), involved AS (
 SELECT group_id AS id FROM events
 UNION ALL SELECT m.previous_group FROM v2_entry_change_member m JOIN events e ON e.id=m.change_id WHERE m.restored_by=0
 UNION ALL SELECT m.following_group FROM v2_entry_change_member m JOIN events e ON e.id=m.change_id WHERE m.restored_by=0
 UNION ALL SELECT group_id FROM v2_entry_incident WHERE closed_at=0
 )
 SELECT coalesce(min(id),0) FROM involved WHERE id=ANY($1::bigint[])`, c.Groups, e.pre.state.Epoch).Scan(&pending)
	if err != nil {
		return err
	}
	if pending != 0 {
		return fmt.Errorf("分组 #%d 仍有未处理事件，请先复核", pending)
	}
	if _, err = e.tx.ExecContext(ctx, "SET LOCAL forest.route_delete_empty='on'"); err != nil {
		return err
	}
	res, err := e.tx.ExecContext(ctx, `DELETE FROM v2_dispatch_investigation_group g
 WHERE g.id=ANY($1::bigint[]) AND g.address_id=$2 AND ((g.address_id>0 AND g.route_scope='business') OR `+routeFeedbackSQL+`) AND g.temporary_host=''
 AND NOT EXISTS(SELECT FROM v2_entry_feedback_member f WHERE f.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_entry_assignment a WHERE a.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_entry_maintenance m WHERE m.group_id=g.id)
 AND NOT EXISTS(SELECT FROM v2_entry_scope_policy p WHERE p.receive_group=g.id)`, c.Groups, c.Address)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(c.Groups)) {
		return errors.New("所选分组中有非空组、维护组、接收目标或范围不符，整批取消")
	}
	if _, err = e.tx.ExecContext(ctx, `DELETE FROM v2_entry_auto_checkpoint WHERE group_id=ANY($1::bigint[])`, c.Groups); err != nil {
		return err
	}
	// Inspect the remaining inventory once for the whole batch. A shared
	// default, global rule, group or alias must not be cooled as a free host.
	refs, err := scopedRouteResources(ctx, e.tx, e.pre.state.At)
	if err != nil {
		return err
	}
	for host := range hosts {
		if occupied, _ := refs.occupied(host, 0); occupied {
			delete(hosts, host)
		}
	}
	if len(hosts) > 0 {
		_, err = e.tx.ExecContext(ctx, `INSERT INTO v2_entry_cooldown(host,released_at,until_at)
 SELECT h,$2::bigint,$2::bigint+1800 FROM unnest($1::text[]) AS candidates(h)
 WHERE NOT EXISTS(SELECT FROM v2_dispatch_investigation_group WHERE active AND h IN(host,ordinary_host,temporary_host))
 AND NOT EXISTS(SELECT FROM v2_dispatch_check_target WHERE kind='pool' AND host=h)
 ON CONFLICT(host) DO UPDATE SET released_at=EXCLUDED.released_at,until_at=EXCLUDED.until_at`, sortedRouteKeys(hosts), e.pre.state.At)
		if err != nil {
			return err
		}
	}
	return nil
}
