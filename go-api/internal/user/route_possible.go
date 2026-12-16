package user

import (
	"context"
	"forest/go-api/internal/subscribelink"
)

// RouteOverride is the address part of a whole-subscription rule. It does
// not expose a raw link, authentication field or account metadata.
type RouteOverride struct {
	Rule               int64
	Host               string
	Replacement        bool
	ExcludeIndependent bool
}

func ReadRouteOverrides(ctx context.Context, q DispatchQueryer) (func(int64) RouteOverride, error) {
	selector, err := readInsiderSelector(ctx, q, true)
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
			// Appending an extra node is not an address override. A migrated
			// rule can still hide the user's independent nodes.
			return RouteOverride{ExcludeIndependent: r.ExcludeIndependent}
		}
		return RouteOverride{Rule: r.ID, Host: NormalizeDispatchHost(r.Host), Replacement: replace, ExcludeIndependent: r.ExcludeIndependent}
	}, nil
}

type RouteNodePermissions struct{ groups []int64 }

func ParseRouteNodePermissions(serverGroups string) RouteNodePermissions {
	return RouteNodePermissions{parseIDString(serverGroups)}
}
func (r RouteNodePermissions) Allows(group int64) bool { return serverGroupAllowed(r.groups, group) }
