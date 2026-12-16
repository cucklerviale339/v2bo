package admin

import (
	"fmt"
	"forest/go-api/internal/platform/addrutil"
	u "forest/go-api/internal/user"
	"sort"
)

// RouteComparison is deliberately link-free. It can be archived separately
// from the restricted database backup without exposing subscription material.
type RouteComparison struct {
	Members      int               `json:"members"`
	Before       int               `json:"before"`
	After        int               `json:"after"`
	Changed      int               `json:"changed"`
	ChangedNodes int               `json:"changed_nodes"`
	SameHost     int               `json:"source_only"`
	SameHostIDs  []int64           `json:"source_only_ids,omitempty"`
	Added        int               `json:"added"`
	Removed      int               `json:"removed"`
	Unknown      int               `json:"unknown"`
	UnknownIDs   []int64           `json:"unknown_ids,omitempty"`
	Sources      map[string]int    `json:"sources"`
	Differences  []RouteDifference `json:"differences"`
}
type RouteDifference struct {
	User     int64    `json:"user"`
	Reason   string   `json:"reason"`
	Count    int      `json:"count"`
	OldGroup int64    `json:"old_group,omitempty"`
	NewGroup int64    `json:"new_group,omitempty"`
	Rule     int64    `json:"rule,omitempty"`
	Nodes    []string `json:"nodes"`
	OldHost  string   `json:"old_host,omitempty"`
	NewHost  string   `json:"new_host,omitempty"`
}
type routeCheckKey struct {
	User int64
	Node string
}
type routeDiffKey struct {
	user             int64
	why              string
	from, to, rule   int64
	oldHost, newHost string
}

func migrationHost(d comparedRoute) string {
	if d.Unknown || d.Source == "extra" || !addrutil.IsIPOrHostname(d.Host) {
		return ""
	}
	return d.Host
}

// Each comparison operates on a batch of distinct users. No user's results
// can straddle two batches, so each number is a sum of disjoint sets.
func (r *RouteComparison) merge(v RouteComparison) {
	r.Members += v.Members
	r.Before += v.Before
	r.After += v.After
	r.Changed += v.Changed
	r.ChangedNodes += v.ChangedNodes
	r.SameHost += v.SameHost
	r.SameHostIDs = append(r.SameHostIDs, v.SameHostIDs...)
	r.Added += v.Added
	r.Removed += v.Removed
	r.Unknown += v.Unknown
	r.UnknownIDs = append(r.UnknownIDs, v.UnknownIDs...)
	for key, n := range v.Sources {
		r.Sources[key] += n
	}
	r.Differences = append(r.Differences, v.Differences...)
}
func compareRouteMigration(previous, next []u.RouteDecision, include map[int64]bool) (RouteComparison, error) {
	res := RouteComparison{Members: len(include), Sources: map[string]int{}, Differences: []RouteDifference{}}
	before := make(map[routeCheckKey]comparedRoute, len(previous))
	seen := map[routeCheckKey]bool{}
	changes := map[routeDiffKey][]string{}
	changed := map[int64]bool{}
	same := map[int64]bool{}
	sources := map[string]map[int64]bool{}
	uncertain := map[int64]bool{}
	for _, x := range previous {
		if !include[x.User] {
			continue
		}
		k := routeCheckKey{x.User, x.Node}
		if _, dup := before[k]; dup {
			return res, fmt.Errorf("旧订阅中用户 #%d 的节点 %s 重复", x.User, x.Node)
		}
		before[k] = comparedRoute{x.Host, x.Source, x.Group, x.Address, x.Rule, x.Port, x.Unknown}
		res.Before++
	}
	add := func(k routeCheckKey, a, b comparedRoute, why string) {
		key := routeDiffKey{k.User, why, a.Group, b.Group, max(a.Rule, b.Rule), migrationHost(a), migrationHost(b)}
		changes[key] = append(changes[key], k.Node)
		changed[key.user] = true
		res.ChangedNodes++
	}
	for _, x := range next {
		if !include[x.User] {
			continue
		}
		k := routeCheckKey{x.User, x.Node}
		if seen[k] {
			return res, fmt.Errorf("新订阅中用户 #%d 的节点 %s 重复", x.User, x.Node)
		}
		seen[k] = true
		res.After++
		label := x.Source
		if x.Unknown {
			uncertain[x.User] = true
			label = "unknown"
		} else if x.Source == "default" && x.Address == 0 {
			label = "outside_default"
		}
		if sources[label] == nil {
			sources[label] = map[int64]bool{}
		}
		sources[label][x.User] = true
		a, found := before[k]
		b := comparedRoute{x.Host, x.Source, x.Group, x.Address, x.Rule, x.Port, x.Unknown}
		if !found {
			res.Added++
			add(k, a, b, "新增可见节点")
			continue
		}
		if a.Host == b.Host && a.Port == b.Port && a.Unknown == b.Unknown {
			if a != b {
				same[x.User] = true
			}
			continue
		}
		why := "地址变化"
		switch {
		case x.Unknown:
			why = "客户端条件待核对"
		case x.Source == "insider":
			why = "全局指定覆盖"
		case a.Source == "group" && b.Source == "default":
			why = "旧条件归组回到节点默认"
		case a.Source == "rule":
			why = "旧直发规则退出"
		case a.Source == "fixed":
			why = "旧统一入口退出"
		case a.Group != b.Group:
			why = "范围内归属变化"
		}
		add(k, a, b, why)
	}
	for k, a := range before {
		if !seen[k] {
			res.Removed++
			add(k, a, comparedRoute{}, "移除可见节点")
		}
	}
	res.Changed = len(changed)
	res.Unknown = len(uncertain)
	res.UnknownIDs = sortedRouteKeys(uncertain)
	// Count a user in the source-only list once, and never if a different
	// node also moved. Batches follow increasing user ID, preserving a stable
	// comparison digest even when the database returns nodes out of order.
	for uid := range changed {
		delete(same, uid)
	}
	res.SameHostIDs = sortedRouteKeys(same)
	res.SameHost = len(res.SameHostIDs)
	for source, ids := range sources {
		res.Sources[source] = len(ids)
	}
	for k, nodes := range changes {
		sort.Strings(nodes)
		res.Differences = append(res.Differences, RouteDifference{k.user, k.why, len(nodes), k.from, k.to, k.rule, nodes, k.oldHost, k.newHost})
	}
	sort.Slice(res.Differences, func(i, j int) bool {
		a, b := res.Differences[i], res.Differences[j]
		if a.User != b.User {
			return a.User < b.User
		}
		return a.Nodes[0] < b.Nodes[0]
	})
	return res, nil
}
