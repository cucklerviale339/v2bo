package user

import (
	"context"
	"fmt"
	"forest/go-api/internal/platform/addrutil"
	"sort"
	"strings"
)

// AddressRuleSpec reuses the exact selector parser and priority order of the
// subscription path. The caller supplies rules in sort/id order.
type AddressRuleSpec = nodeAddressRule
type AddressLayout struct{ index dispatchRuleIndex }

func NewAddressLayout(rules []AddressRuleSpec) AddressLayout {
	return AddressLayout{indexDispatchRules(rules)}
}
func (l AddressLayout) Winner(id int64) AddressRuleSpec { v, _ := l.index.resolve(id); return v }

type AddressConflict struct {
	Rule, Winner    int64
	Range           string
	Accounts, Valid int
}

func spanAccountCount(ids []int64, start, end int64) int {
	return sort.Search(len(ids), func(i int) bool { return ids[i] > end }) - sort.Search(len(ids), func(i int) bool { return ids[i] >= start })
}

// Accounts are sorted, and ranges are intersected without enumerating IDs.
// A range can be completely shadowed even if it contains no current accounts.
func (l AddressLayout) Conflicts(rules []AddressRuleSpec, ids, valid []int64) []AddressConflict {
	out := []AddressConflict{}
	for _, r := range rules {
		_, spans := dispatchRuleScopes([]nodeAddressRule{r})
		for _, raw := range spans {
			start := sort.Search(len(l.index), func(i int) bool { return l.index[i].end >= raw.start })
			for _, owned := range l.index[start:] {
				if owned.start > raw.end {
					break
				}
				if owned.rule.ID == r.ID {
					continue
				}
				lo, hi := max(owned.start, raw.start), min(owned.end, raw.end)
				label := fmt.Sprint(lo)
				if hi != lo {
					label = fmt.Sprintf("%d-%d", lo, hi)
				}
				out = append(out, AddressConflict{r.ID, owned.rule.ID, label, spanAccountCount(ids, lo, hi), spanAccountCount(valid, lo, hi)})
			}
		}
	}
	return out
}
func (l AddressLayout) Future(rule, maxID int64) bool {
	for _, r := range l.index {
		if r.rule.ID == rule && r.end > maxID {
			return true
		}
	}
	return false
}

// AddressOrigin records a reference in a visible, bound, ordinary node's own
// host expression. Do not expose its raw conditions or count it as a delivery.
type AddressOrigin struct {
	Group       int64
	Conditional bool
	Nodes       []string
}

func AddressOrigins(ctx context.Context, q DispatchQueryer) (map[string][]AddressOrigin, error) {
	type key struct {
		host  string
		group int64
	}
	found := map[key]map[string]bool{}
	conditional := map[key]bool{}
	for _, t := range serverFetchTables {
		filter := ""
		if t.serverType == "v2node" {
			filter = " AND NOT s.independent_entry"
		}
		rows, err := q.QueryContext(ctx, `SELECT b.address_group_id,s.id,s.host FROM `+t.table+` s
 JOIN v2_node_address_binding b ON b.server_type=$1 AND b.server_id=s.id
 JOIN v2_node_address_group g ON g.id=b.address_group_id
 WHERE s."show"=1`+filter, t.serverType)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, group int64
			var raw string
			if err = rows.Scan(&group, &id, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			for _, expr := range strings.Split(raw, ",") {
				host, _, hasCondition := strings.Cut(expr, "(")
				host = NormalizeDispatchHost(host)
				if host == "" || !addrutil.IsIPOrHostname(host) {
					continue
				}
				k := key{host, group}
				if found[k] == nil {
					found[k] = map[string]bool{}
				}
				found[k][nodeAddressServerKey(t.serverType, id)] = true
				conditional[k] = conditional[k] || hasCondition
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := map[string][]AddressOrigin{}
	for k, nodes := range found {
		v := AddressOrigin{Group: k.group, Conditional: conditional[k]}
		for name := range nodes {
			v.Nodes = append(v.Nodes, name)
		}
		sort.Strings(v.Nodes)
		out[k.host] = append(out[k.host], v)
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool { return list[i].Group < list[j].Group })
	}
	return out, nil
}
