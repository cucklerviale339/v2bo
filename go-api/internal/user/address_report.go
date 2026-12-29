package user

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

type AddressRoute struct {
	Host          string
	Source        string
	GroupID, Root int64
	Node          string
}
type AddressMember struct {
	ID                      int64
	Email                   string
	Routes                  []AddressRoute
	Rule                    int64
	BoundGroup              int64 `json:",omitempty"`
	Config, Before, After   string
	Changed, Valid, Outside bool
}
type AddressRuleStats struct {
	Accounts, Valid, Direct int
	Future                  bool
	Overlap                 []int64
	Sources                 map[string]int
	Dependencies            map[int64]int
	Destinations            map[string]int
	Members                 []AddressMember
}
type AddressChange struct {
	Before, After string
	Count         int
}
type AddressReport struct {
	Enabled, Preview, CanPreview              bool
	At                                        int64
	Rules                                     map[int64]*AddressRuleStats
	Changes                                   []AddressChange
	Affected                                  int
	IDs, ValidIDs                             []int64 `json:"-"`
	Conflicts                                 []AddressConflict
	All                                       []AddressMember `json:"-"`
	MaskedBound, MaskedValid                  int             `json:"-"`
	Total, Direct, Covered, Hidden, Unmatched int
	Hosts                                     map[string]*AddressCounts
}

type AddressCounts struct{ Total, Direct, Covered int }

func addressRoutes(nodes []map[string]any, selector *nodeAddressSelector, insiders *insiderSelector, assignments []InvestigationAssignment, account serverFetchUser, ua string, now int64) []AddressRoute {
	seen := map[AddressRoute]bool{}
	var routes []AddressRoute
	type result struct{ routes []AddressRoute }
	var memo map[string]result
	if len(nodes) > 1 {
		memo = map[string]result{}
	}
	add := func(r AddressRoute) {
		if r.Host != "" && r.Host != "<nil>" && !seen[r] {
			routes = append(routes, r)
			seen[r] = true
		}
	}
	_, inside := insiders.Resolve(account.ID)
	if inside {
		return nil
	}
	extraAdded := false
	for _, node := range nodes {
		nodeKey := nodeAddressServerKey(fmt.Sprint(node["type"]), mapInt64(node["id"]))
		// All nodes in this call belong to the same address group. Equal base
		// host expressions resolve identically for a given account. Keep node keys
		// distinct for the preview even when a result can be reused.
		expr, _ := node["host"].(string)
		if cached, ok := memo[expr]; ok && expr != "" {
			for _, route := range cached.routes {
				route.Node = nodeKey
				add(route)
			}
			continue
		}
		item := copyStringAnyMap(node)
		extra, keep, assignment := resolveSubscriptionNodeMatch(item, selector, insiders, assignments, account, ua, now)
		if extra != nil && !extraAdded {
			extraAdded = true
			// The subscription appends an extra rule once, irrespective of how many
			// ordinary nodes it replaces. Only memoize the managed node below.
			for index, entry := range appendNodeAddressExtraNodes(nil, []nodeAddressRule{*extra}) {
				add(AddressRoute{Node: fmt.Sprintf("额外节点-%d", index+1), Host: NormalizeDispatchHost(fmt.Sprint(entry["host"])), Source: "额外节点"})
			}
		}
		start := len(routes)
		if !keep {
			if memo != nil {
				memo[expr] = result{routes[start:]}
			}
			continue
		}
		r := AddressRoute{Node: nodeKey, Host: NormalizeDispatchHost(fmt.Sprint(item["host"])), Source: "节点原址"}
		if assignment != nil {
			r.GroupID, r.Root = assignment.GroupID, assignment.RootID
			r.Source = "业务分组"
			if assignment.OriginHost == "*" {
				r.Source = "全站分组"
			}
		} else if selector.fixedHostForNode(fmt.Sprint(item["type"]), mapInt64(item["id"])) != "" {
			r.Source = "统一入口"
		} else if _, ok := item["host"].(AddressGroupHost); ok {
			r.Source = "直接下发"
		}
		add(r)
		if memo != nil {
			memo[expr] = result{routes[start:]}
		}
	}
	return routes
}

func (s *AddressRuleStats) record(a serverFetchUser, email string, routes []AddressRoute, details bool) {
	s.Valid++
	if len(routes) == 0 {
		routes = []AddressRoute{{Source: "无可见节点"}}
	}
	sources := map[string]bool{}
	hosts := map[string]bool{}
	groups := map[int64]bool{}
	for _, r := range routes {
		sources[r.Source] = true
		if r.Host != "" {
			hosts[r.Host] = true
		}
		if r.Source == "业务分组" {
			groups[r.GroupID] = true
		}
	}
	for k := range sources {
		s.Sources[k]++
	}
	for k := range hosts {
		s.Destinations[k]++
	}
	for k := range groups {
		s.Dependencies[k]++
	}
	if sources["直接下发"] {
		s.Direct++
	}
	if details {
		s.Members = append(s.Members, AddressMember{ID: a.ID, Email: email, Routes: routes, Valid: true})
	}
}

func addressSet(routes []AddressRoute) string {
	seen := map[string]bool{}
	var hosts []string
	for _, r := range routes {
		if r.Host != "" && !seen[r.Host] {
			hosts = append(hosts, r.Host)
			seen[r.Host] = true
		}
	}
	sort.Strings(hosts)
	return strings.Join(hosts, ", ")
}

// Preview is computed only on explicitly enabled test servers, using the same read snapshot.
func AddressGroupReport(ctx context.Context, q DispatchQueryer, id, detail, now int64, enabled, preview bool) (*AddressReport, error) {
	return buildAddressReport(ctx, q, id, detail, now, enabled, preview, nil)
}

type AddressDraft struct {
	Rules []AddressRuleSpec
	Fixed string
}

func AddressDraftReport(ctx context.Context, q DispatchQueryer, id, now int64, draft AddressDraft) (*AddressReport, error) {
	return buildAddressReport(ctx, q, id, -1, now, true, false, &draft)
}
func buildAddressReport(ctx context.Context, q DispatchQueryer, id, detail, now int64, enabled, preview bool, draft *AddressDraft) (*AddressReport, error) {
	out := &AddressReport{Hosts: map[string]*AddressCounts{}, Enabled: enabled, Preview: preview, At: now, Rules: map[int64]*AddressRuleStats{}}
	if !enabled && !preview {
		return out, nil
	}
	nodes, err := loadDispatchNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	on := nodes.addresses
	if !enabled {
		on, err = loadAddressGroups(ctx, q, id)
		if err != nil {
			return nil, err
		}
	}
	if draft != nil {
		on.rules[id] = draft.Rules
		on.fixedHosts[id] = draft.Fixed
	}
	rules := on.rules[id]
	index := indexDispatchRules(rules)
	on.indexes = map[int64]dispatchRuleIndex{id: index}
	for _, r := range rules {
		out.Rules[r.ID] = &AddressRuleStats{Sources: map[string]int{}, Dependencies: map[int64]int{}, Destinations: map[string]int{}}
	}
	for _, rule := range rules {
		_, raw := dispatchRuleScopes([]nodeAddressRule{rule})
		winners := map[int64]bool{}
		for _, span := range raw {
			for _, owned := range index {
				if owned.start > span.end {
					break
				}
				if owned.end >= span.start && owned.rule.ID != rule.ID {
					winners[owned.rule.ID] = true
				}
			}
		}
		for k := range winners {
			out.Rules[rule.ID].Overlap = append(out.Rules[rule.ID].Overlap, k)
		}
		sort.Slice(out.Rules[rule.ID].Overlap, func(i, j int) bool { return out.Rules[rule.ID].Overlap[i] < out.Rules[rule.ID].Overlap[j] })
	}
	byPermission := map[int64][]map[string]any{}
	needUA := false
	for _, node := range nodes.servers {
		key := nodeAddressServerKey(fmt.Sprint(node["type"]), mapInt64(node["id"]))
		if on.bindings[key] != id {
			continue
		}
		for _, p := range parseIDString(fmt.Sprint(node["group_id"])) {
			byPermission[p] = append(byPermission[p], node)
		}
		needUA = needUA || strings.Contains(fmt.Sprint(node["host"]), "(U")
	}
	assignments, err := LoadInvestigationAssignments(ctx, q, 0)
	if err != nil {
		return nil, err
	}
	byUser := map[int64][]InvestigationAssignment{}
	for _, a := range assignments {
		byUser[a.UserID] = append(byUser[a.UserID], a)
	}
	// Report the underlying membership even while global or special rules
	// mask it. Do not attribute these accounts to a residual range.
	bound, err := ScopeGroups(ctx, q, id)
	if err != nil {
		return nil, err
	}
	emailColumn := "''"
	if detail != 0 && detail != -2 {
		emailColumn = "COALESCE(u.email,'')"
	}
	rows, err := q.QueryContext(ctx, `SELECT u.id,COALESCE(u.group_id,0),COALESCE(u.plan_id,0),COALESCE(u.created_at,0),
 COALESCE(p.id IS NOT NULL AND `+validSubscriberSQL+`,false),`+emailColumn+`,CASE WHEN p.id IS NOT NULL AND `+validSubscriberSQL+` THEN `+lastSubscriptionClient(needUA)+` ELSE '' END
 FROM v2_user u LEFT JOIN v2_plan p ON p.id=u.plan_id ORDER BY u.id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	off := &nodeAddressSelector{}
	changes := map[[2]string]int{}
	for rows.Next() {
		var a serverFetchUser
		var valid bool
		var email, ua string
		if err := rows.Scan(&a.ID, &a.GroupID, &a.PlanID, &a.CreatedAt, &valid, &email, &ua); err != nil {
			return nil, err
		}
		out.IDs = append(out.IDs, a.ID)
		// Keep the account boundary for future-ID checks. A private override
		// is neither a managed destination nor a missing or unmatched entry.
		if _, inside := nodes.insiders.Resolve(a.ID); inside {
			// Keep the underlying roster totals without exposing a private
			// destination, rule or member in the address report.
			if detail == -1 && bound[a.ID] != 0 {
				out.MaskedBound++
				if valid {
					out.MaskedValid++
				}
			}
			continue
		}
		if valid {
			out.ValidIDs = append(out.ValidIDs, a.ID)
		}
		rule, matched := index.resolve(a.ID)
		if bound[a.ID] != 0 {
			rule, matched = nodeAddressRule{}, false
		}
		if matched {
			out.Rules[rule.ID].Accounts++
		}
		m := AddressMember{ID: a.ID, Email: email, Valid: valid, Rule: rule.ID, Config: rule.Host, BoundGroup: bound[a.ID]}
		if !valid {
			if detail == -1 {
				out.All = append(out.All, m)
			}
			continue
		}
		visible := byPermission[a.GroupID]
		routes := addressRoutes(visible, on, nil, byUser[a.ID], a, ua, now)
		if !matched && m.BoundGroup == 0 && len(visible) == 0 {
			if detail == -1 {
				m.Outside = true
				out.All = append(out.All, m)
			}
			continue
		}
		m.Routes = routes
		if !matched && m.BoundGroup == 0 {
			out.Unmatched++
		}
		out.Total++
		countRoutes(out, routes)
		if matched {
			out.Rules[rule.ID].record(a, email, routes, detail == rule.ID)
		}
		if preview {
			offRoutes := addressRoutes(visible, off, nil, byUser[a.ID], a, ua, now)
			old := addressSet(offRoutes)
			next := addressSet(routes)
			if enabled {
				old, next = next, old
			}
			if nodeSet(offRoutes) != nodeSet(routes) {
				if old == next {
					old, next = nodeSet(offRoutes), nodeSet(routes)
					if enabled {
						old, next = next, old
					}
				}
				m.Changed = true
				m.Before = old
				m.After = next
				changes[[2]string{old, next}]++
				out.Affected++
			}
		}
		if detail < 0 {
			out.All = append(out.All, m)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if draft == nil {
		layout := AddressLayout{index: index}
		out.Conflicts = layout.Conflicts(rules, out.IDs, out.ValidIDs)
		var maxID int64
		if len(out.IDs) > 0 {
			maxID = out.IDs[len(out.IDs)-1]
		}
		for k, st := range out.Rules {
			st.Future = layout.Future(k, maxID)
		}
	}
	out.IDs = nil
	out.ValidIDs = nil
	for pair, n := range changes {
		out.Changes = append(out.Changes, AddressChange{pair[0], pair[1], n})
	}
	sort.Slice(out.Changes, func(i, j int) bool {
		a, b := out.Changes[i], out.Changes[j]
		if a.Before != b.Before {
			return a.Before < b.Before
		}
		return a.After < b.After
	})
	return out, nil
}
func nodeSet(routes []AddressRoute) string {
	var keys []string
	for _, r := range routes {
		keys = append(keys, r.Node+" → "+r.Host)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
func countRoutes(out *AddressReport, routes []AddressRoute) {
	seen := map[string]AddressCounts{}
	direct, covered := false, false
	for _, r := range routes {
		if r.Host == "" {
			continue
		}
		c := seen[r.Host]
		if r.Source == "直接下发" {
			direct = true
			c.Direct = 1
		}
		if r.Source == "业务分组" || r.Source == "全站分组" {
			covered = true
			c.Covered = 1
		}
		seen[r.Host] = c
	}
	for h, c := range seen {
		if out.Hosts[h] == nil {
			out.Hosts[h] = &AddressCounts{}
		}
		v := out.Hosts[h]
		v.Total++
		v.Direct += c.Direct
		v.Covered += c.Covered
	}
	if direct {
		out.Direct++
	}
	if covered {
		out.Covered++
	}
	if len(seen) == 0 {
		out.Hidden++
	}
}
