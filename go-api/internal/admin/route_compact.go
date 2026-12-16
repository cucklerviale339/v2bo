package admin

import (
	u "forest/go-api/internal/user"
	"hash/maphash"
	"slices"
)

// The pointer is an identity of immutable rows within this pair of request
// snapshots only. Never share this cache between transactions or API calls.
type routeViewPair struct {
	before, after *u.RouteDecision
	selected      bool
}

func routeViewKey(before, after []u.RouteDecision, selected bool) routeViewPair {
	p := routeViewPair{selected: selected}
	if len(before) > 0 {
		p.before = &before[0]
	}
	if len(after) > 0 {
		p.after = &after[0]
	}
	return p
}

// A 16,000-user edit can otherwise repeat the same 300 node labels nearly
// five million times in both the browser response and PostgreSQL history.
// Preserve individual IDs and reasons. Set indices start at 1 for backward
// compatibility with uncompressed old records.
func (r *RouteResult) compactNodes() {
	labels := 0
	for i := range r.Items {
		labels += len(r.Items[i].Nodes)
	}
	if labels <= 8192 || len(r.NodeSets) > 0 {
		return
	}
	var h maphash.Hash
	index := map[uint64][]int{}
	seen := map[*string]int{}
	for i := range r.Items {
		v := &r.Items[i]
		if len(v.Nodes) == 0 {
			continue
		}
		key := &v.Nodes[0]
		id := seen[key]
		if id == 0 || len(r.NodeSets[id-1]) != len(v.Nodes) {
			h.Reset()
			for _, s := range v.Nodes {
				h.WriteString(s)
				h.WriteByte(0)
			}
			hash := h.Sum64()
			id = 0
			for _, candidate := range index[hash] {
				if slices.Equal(v.Nodes, r.NodeSets[candidate-1]) {
					id = candidate
					break
				}
			}
			if id == 0 {
				r.NodeSets = append(r.NodeSets, v.Nodes)
				id = len(r.NodeSets)
				index[hash] = append(index[hash], id)
			}
			seen[key] = id
		}
		v.NodeSet = id
		v.Nodes = nil
	}
}
