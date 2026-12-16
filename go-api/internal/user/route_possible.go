package user

import (
	"context"
	"forest/go-api/internal/subscribelink"
)

// RouteOverride is the address part of a whole-subscription rule. It does
// not expose a raw link, authentication field or account metadata.
type RouteOverride struct {
	Rule        int64
	Host        string
	Replacement bool
}

func ReadRouteOverrides(ctx context.Context, q DispatchQueryer) (func(int64) RouteOverride, error) {
	selector, err := loadInsiderSelectorFrom(ctx, q)
	if err != nil {
		return nil, err
	}
	rules := make([]nodeAddressRule, 0, len(selector.rules))
	for _, r := range selector.rules {
		rules = append(rules, r.nodeAddressRule)
	}
	selector.index = indexDispatchRules(rules)
	return func(id int64) RouteOverride {
		r, ok := selector.Resolve(id)
		if !ok {
			return RouteOverride{}
		}
		replace := len(r.ExtraNodes) > 0 && r.ExtraNodesPosition == subscribelink.PositionReplace
		if !replace && r.Host == "" {
			return RouteOverride{}
		}
		return RouteOverride{r.ID, NormalizeDispatchHost(r.Host), replace}
	}, nil
}

type RouteNodePermissions struct{ groups []int64 }

func ParseRouteNodePermissions(serverGroups string) RouteNodePermissions {
	return RouteNodePermissions{parseIDString(serverGroups)}
}
func (r RouteNodePermissions) Allows(group int64) bool { return serverGroupAllowed(r.groups, group) }
