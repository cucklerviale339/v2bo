package admin

import (
	"context"
	"database/sql"
	"errors"
)

// Keep promotion gates separate from the monitoring sessions. A paused
// promotion does not disarm reception, outage handling or the health clock.
type routePromotionPolicy struct {
	SitePaused      bool
	ScopePaused     bool
	ObservationOnly bool
	Kind            string
	Frozen          bool
	SmallRoster     bool
}

func (p routePromotionPolicy) reason(role string) string {
	switch {
	case role == "whitelist":
		return "老实人组已是最高阶段"
	case role == "review":
		return "复核组须人工处理"
	case p.Kind == "confirmed":
		return "确认组不自动晋级"
	case role != "ordinary" && role != "stable":
		return "当前阶段不自动晋级"
	case p.SitePaused:
		return "全站已暂停自动晋级"
	case p.ScopePaused:
		return "本范围已暂停自动晋级"
	case p.ObservationOnly && role != "ordinary":
		return "全站仅允许普通观察组晋级，稳定组保留原阶段"
	case p.ObservationOnly && p.Kind != "observation":
		return "全站仅允许普通观察组晋级，当前组不属于观察组"
	case p.ObservationOnly && p.Frozen:
		return "全站仅允许未冻结的普通观察组晋级，当前名单已冻结"
	case p.SmallRoster:
		return "在册成员未满两人，暂不自动晋级"
	}
	return ""
}

// The board uses the same checks as the worker, independently of the last
// saved monitoring sample. A policy edit is visible before the next poll.
func routePromotionReason(p *routeSnapshot, g *RouteGroup) string {
	if g == nil || !g.Active {
		return "已停用的分组不自动晋级"
	}
	if g.Address <= 0 || g.Role == "feedback" {
		return "手动反馈组不自动晋级"
	}
	scope := p.scopes[g.Address]
	if scope == nil {
		return "所属范围未启用"
	}
	if g.ReviewAt != 0 || g.TemporaryHost != "" {
		return "维护期间暂停自动晋级"
	}
	if g.ManualOnly {
		return "仅人工管理的组不自动晋级"
	}
	if g.Policy != "smart" {
		return "当前分组策略不自动晋级"
	}
	rule := routePromotionPolicy{
		SitePaused: p.state.PromotionPaused, ScopePaused: scope.PromotionPaused,
		ObservationOnly: p.state.PromotionObservationOnly, Kind: g.Kind,
		Frozen: g.RosterFrozen, SmallRoster: g.Total < 2,
	}
	if reason := rule.reason(g.Role); reason != "" {
		return reason
	}
	if !p.state.AutoEnabled || p.state.Snapshot > 0 {
		return "全站自动处理已暂停"
	}
	if !scope.Enabled {
		return "本范围自动处理已暂停"
	}
	if scope.Nodes == 0 {
		return "本范围没有绑定节点"
	}
	return ""
}

func applyRoutePromotion(ctx context.Context, tx *sql.Tx, p *routeSnapshot, c RouteCommand) error {
	if c.Action != "promotion" || c.Address < 0 || c.Group != 0 || c.Target != 0 || c.Event != 0 ||
		len(c.Groups) != 0 || len(c.Users) != 0 || len(c.Nodes) != 0 || c.Host != "" || c.Name != "" ||
		c.Enabled || c.Shared || c.Hours != 0 || c.Insider != nil || c.Server != nil {
		return errors.New("请单独选择全站或一个节点范围的晋级方式")
	}
	var result sql.Result
	var err error
	if c.Address == 0 {
		paused, observation := false, p.state.PromotionObservationOnly
		switch c.Policy {
		case "paused":
			// Keep the previous observation restriction while paused. Only an
			// explicit full-policy selection can turn that restriction off.
			paused = true
		case "observation":
			observation = true
		case "all":
			observation = false
		default:
			return errors.New("全站晋级方式无效")
		}
		if paused == p.state.PromotionPaused && observation == p.state.PromotionObservationOnly {
			return errors.New("全站晋级设置没有变化")
		}
		result, err = tx.ExecContext(ctx, `UPDATE v2_entry_routing
 SET promotion_paused=$1,promotion_observation_only=$2
 WHERE id=1 AND enabled AND promotion_paused=$3 AND promotion_observation_only=$4`,
			paused, observation, p.state.PromotionPaused, p.state.PromotionObservationOnly)
	} else {
		scope := p.scopes[c.Address]
		if scope == nil || (c.Policy != "paused" && c.Policy != "inherit") {
			return errors.New("节点范围只能暂停晋级或继承全站设置")
		}
		paused := c.Policy == "paused"
		if paused == scope.PromotionPaused {
			return errors.New("本范围晋级设置没有变化")
		}
		// A scope with no previous settings remains disarmed. Never touch
		// its receiver, observation start or session on a promotion edit.
		result, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_scope_policy(address_id,promotion_paused)
 VALUES($1,$2) ON CONFLICT(address_id) DO UPDATE SET promotion_paused=EXCLUDED.promotion_paused
 WHERE v2_entry_scope_policy.promotion_paused IS DISTINCT FROM EXCLUDED.promotion_paused`,
			c.Address, paused)
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("晋级设置已变化，请重新预览")
	}
	return nil
}
