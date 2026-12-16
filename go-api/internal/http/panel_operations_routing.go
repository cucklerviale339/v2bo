package httpapi

import (
	"context"
	"time"

	"forest/go-api/internal/aiops"
)

// Operations has no request context. Bound the single lookup per catalog,
// including lookups performed while approving an older action. Never cache
// the mode on the adapter: a site can switch in either direction at runtime.
func (p *panelOperations) panelRouteMode(ctx context.Context) (bool, error) {
	if p.state == nil || p.state.admin == nil {
		return false, aiops.ErrUnavailable
	}
	reader, ok := p.state.admin.(interface {
		RoutePlanActive(context.Context) (bool, error)
	})
	if !ok {
		return false, nil // Legacy services have no routing switch.
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	active, err := reader.RoutePlanActive(ctx)
	if err != nil {
		return false, aiops.ErrUnavailable
	}
	return active, nil
}

// The legacy address endpoint mixes new bindings with archived rules. It is
// not an allocation report. Old client-entry schemas also have no meaning in
// display-only mode, including the POST that used to resolve remote sources.
func panelLegacyRouteOnly(path string) bool {
	switch path {
	case "/server/address/fetch", "/server/client-entry/resolve", "/server/client-entry/save", "/server/client-entry/drop":
		return true
	default:
		return retiredRoutePath(path)
	}
}

func (p *panelOperations) validatePanelRoute(ctx context.Context, path string) error {
	if !panelLegacyRouteOnly(path) {
		return nil
	}
	active, err := p.panelRouteMode(ctx)
	if err != nil {
		return err
	}
	if active {
		return aiops.ErrConflict
	}
	return nil
}

// Keep every permission, verb, path and parameter schema from the existing
// allowlist. Only adjust the explanation on read operations returned to AI.
func panelRoutedDescription(op aiops.PanelOperation, known bool) string {
	var description string
	switch op.Name {
	case "nodes.list":
		description = op.Description + "。host 是节点默认地址。内鬼管理对全部可用节点全局生效，其次看绑定地址组的谁是卧底成员分组，最后用节点默认地址。更改前请在对应管理页预览。"
	case "insider_rules.list":
		description = "查询内鬼管理全局规则和用户范围。命中后对该用户全部可用节点优先生效，节点权限保持不变。修改请在内鬼管理预览。"
	case "client_entries.list":
		description = "按可选 id 查询客户端分组展示设置和节点关联。历史来源已停用，客户端地址由统一订阅下发。展示调整请到客户端分组。"
	case "entry_monitors.list":
		description = "查询入口监控、来源和探针状态。include_deleted=true 包含已删除监控。探测成功和预计下发均不能证明用户已收到节点。实际响应请在备用监控的谁是卧底分组核对。"
	case "entry_checks.history", "entry_checks.continuous_history", "entry_checks.results":
		description = op.Description + "。仅供核对历史探测，不能据此判断当前成员归属或实际下发。"
	default:
		return op.Description
	}
	if !known {
		return "暂时无法确认下发模式。此查询仅供核对配置或历史，不能用于判断实际下发，请稍后在管理后台核对。"
	}
	return description
}
