package user

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ScopeGroups includes active, masked and expired business assignments. Global
// membership is a separate override, so it must never replace this reference.
func ScopeGroups(ctx context.Context, q DispatchQueryer, id int64) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.user_id,m.group_id FROM v2_entry_scope_member s
 JOIN v2_dispatch_investigation_member m USING(user_id,link_id)
 WHERE s.address_id=$1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var uid, g int64
		if err = rows.Scan(&uid, &g); err != nil {
			return nil, err
		}
		out[uid] = g
	}
	return out, rows.Err()
}

// projectScopedOrigins is for the legacy inventory and history readers only.
// Subscription resolution never calls it. A retained origin is needed to
// preserve the source of an observation and the current ownership of a group.
// Place these disjoint exact IDs before ordinary residual rules in the catalog.
func projectScopedOrigins(ctx context.Context, q DispatchQueryer, sel *nodeAddressSelector) error {
	if sel == nil || len(sel.bindings) == 0 {
		return nil
	}
	// Reuse the enabled bindings from the same selector. Reopening the
	// address table after the member table inverts the schema lock order
	// while another process is performing its first startup migration.
	var ids []int64
	seen := map[int64]bool{}
	for _, id := range sel.bindings {
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT s.address_id,m.origin_host,coalesce(m.source_id,0),string_agg(s.user_id::text,',' ORDER BY s.user_id)
 FROM v2_dispatch_investigation_group g
 JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
 JOIN v2_entry_scope_member s ON s.user_id=m.user_id AND s.link_id=m.link_id
 WHERE g.active AND g.route_scope='business' AND s.address_id=ANY($1::bigint[])
 GROUP BY s.address_id,m.origin_host,m.source_id ORDER BY 1,2`, ids)
	if err != nil {
		return fmt.Errorf("read scoped inventory: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var origin, ids string
		var source int64
		if err := rows.Scan(&id, &origin, &source, &ids); err != nil {
			return err
		}
		r := nodeAddressRule{sourceID: source, ID: -id, GroupID: id, Host: origin, MatchUserIDs: strings.Split(ids, ",")}
		sel.rules[id] = append([]nodeAddressRule{r}, sel.rules[id]...)
	}
	return rows.Err()
}

// ScopeRemainders preserves the winner for the entire positive ID space,
// including absent IDs, masked accounts, paused subscriptions and future IDs.
// The removed set consists solely of IDs transferred to stable memberships.
// Never expand a range to individual users or let a second-place rule surface.
func ScopeRemainders(rules []AddressRuleSpec, bound []int64) ([]AddressRuleSpec, error) {
	for _, r := range rules {
		if r.ID <= 0 || r.Host == "" || len(r.ExtraNodes) > 0 {
			return nil, fmt.Errorf("规则 #%d 不是普通地址规则", r.ID)
		}
	}
	cuts := make([]dispatchSpan, 0, len(bound))
	for _, uid := range bound {
		if uid <= 0 {
			return nil, fmt.Errorf("成员编号无效")
		}
		cuts = append(cuts, dispatchSpan{uid, uid})
	}
	cuts = mergeDispatchSpans(cuts)
	var result []AddressRuleSpec
	// Preserve the ID of each surviving rule and its priority. Do not combine
	// selectors with different histories just because their IP happens to match.
	for _, r := range rules {
		// Subtract from every layer, including rules shadowed by another rule.
		// Keep exact IDs and ranges separate, even for one-element ranges.
		exact, ranges := r, r
		exact.MatchUserIDRanges = nil
		ranges.MatchUserIDs = nil
		_, ids := dispatchRuleScopes([]AddressRuleSpec{exact})
		_, spans := dispatchRuleScopes([]AddressRuleSpec{ranges})
		r.MatchUserIDs = []string{}
		r.MatchUserIDRanges = []string{}
		for _, s := range subtractDispatchSpans(ids, cuts) {
			for id := s.start; ; id++ {
				r.MatchUserIDs = append(r.MatchUserIDs, strconv.FormatInt(id, 10))
				if id == s.end {
					break
				}
			}
		}
		for _, s := range subtractDispatchSpans(spans, cuts) {
			r.MatchUserIDRanges = append(r.MatchUserIDRanges, fmt.Sprintf("%d-%d", s.start, s.end))
		}
		if len(r.MatchUserIDs)+len(r.MatchUserIDRanges) > 0 {
			result = append(result, r)
		}
	}
	// Also verify the boundaries between disjoint, possibly overlapping selectors.
	oldIndex, newIndex := indexDispatchRules(rules), indexDispatchRules(result)
	points := map[int64]bool{}
	add := func(s dispatchSpan) {
		points[s.start] = true
		points[s.end] = true
		if s.start > 1 {
			points[s.start-1] = true
		}
		if s.end < 1<<63-1 {
			points[s.end+1] = true
		}
	}
	for _, c := range cuts {
		add(c)
	}
	for _, v := range oldIndex {
		add(v.dispatchSpan)
	}
	for _, v := range newIndex {
		add(v.dispatchSpan)
	}
	for uid := range points {
		k := sort.Search(len(cuts), func(i int) bool { return cuts[i].end >= uid })
		moved := k < len(cuts) && cuts[k].start <= uid
		a, ok := oldIndex.resolve(uid)
		b, yes := newIndex.resolve(uid)
		if moved && (!ok || yes) || !moved && (ok != yes || a.ID != b.ID || a.Host != b.Host) {
			return nil, fmt.Errorf("回退规则覆盖范围不一致")
		}
	}
	return result, nil
}
