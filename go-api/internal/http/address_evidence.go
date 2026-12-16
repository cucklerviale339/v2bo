package httpapi

import (
	"context"
	u "forest/go-api/internal/user"
	"sort"
	"strings"
)

// Credit a rule only when the rendered response identifies its endpoint.
// A shared host and port needs an unambiguous name or identical evidence.
func renderedRules(ctx context.Context, servers []map[string]any, actual map[deliveryAddress]map[string]bool) []u.AddressEvidence {
	type sources map[u.AddressEvidence]bool
	endpoints := map[deliveryAddress]sources{}
	named := map[deliveryNode]sources{}
	for _, server := range servers {
		addr := deliveryAddress{u.NormalizeDispatchHost(serverString(server, "host")), firstSubscribePort(server)}
		if len(actual[addr]) == 0 {
			continue
		}
		node := deliveryNode{addr, strings.TrimSpace(serverString(server, "name"))}
		if endpoints[addr] == nil {
			endpoints[addr] = sources{}
		}
		if named[node] == nil {
			named[node] = sources{}
		}
		ev := u.AddressTraceOf(ctx, server)
		endpoints[addr][ev] = true
		named[node][ev] = true
	}
	result := map[int64]u.AddressEvidence{}
	add := func(set sources) {
		if len(set) != 1 {
			return
		}
		for ev := range set {
			if ev.Rule > 0 && !result[ev.Rule].Direct {
				result[ev.Rule] = ev
			}
		}
	}
	for addr, owners := range endpoints {
		if len(owners) == 1 {
			add(owners)
			continue
		}
		for name := range actual[addr] {
			if name != "" && name != "<nil>" {
				add(named[deliveryNode{addr, name}])
			}
		}
	}
	out := []u.AddressEvidence{}
	for _, ev := range result {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rule < out[j].Rule })
	return out
}
