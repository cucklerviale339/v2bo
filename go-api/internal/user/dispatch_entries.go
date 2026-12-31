package user

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/postgres"
	"forest/go-api/internal/platform/userselector"
	"forest/go-api/internal/subscribelink"
)

type DispatchQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// DispatchEntry describes configured ownership in legacy mode and effective
// ownership for eligible subscribers in scoped mode.
// IDs remain strings so JavaScript cannot round large identifiers.
type DispatchEntry struct {
	// Non-nil only in the internal, pre-investigation catalog. Distinguish
	// ownership on attached and unrelated nodes with equal defaults.
	paths        map[int64][]dispatchSpan
	registration *registrationOrigin
	Host         string   `json:"host"`
	UserIDs      []string `json:"user_ids"`
	UserIDRanges []string `json:"user_id_ranges"`
	Sources      []string `json:"sources"`
}

type dispatchSpan struct{ start, end int64 }
type dispatchOwnership struct {
	paths   map[int64][]dispatchSpan
	spans   []dispatchSpan
	sources map[string]struct{}
}
type dispatchRuleScope struct {
	rule  nodeAddressRule
	spans []dispatchSpan
}

// DispatchEntries keeps legacy selector semantics until explicit activation.
func (s *DBService) DispatchEntries(ctx context.Context) ([]DispatchEntry, error) {
	if s.db == nil {
		return nil, ErrUnavailable
	}
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return nil, err
	}
	return MonitorDispatchEntriesFrom(ctx, s.db)
}

// MonitorDispatchEntriesFrom is also used when approving a one-shot check.
// The rule and monitor reads must use the caller's transaction in that case.
func MonitorDispatchEntriesFrom(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, error) {
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		entries, _, err := routeCatalog(ctx, q)
		return entries, err
	}
	nodes, err := loadDispatchNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := projectScopedOrigins(ctx, q, nodes.addresses); err != nil {
		return nil, err
	}
	assignments, err := loadMonitorAssignments(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(nodes.independent) > 0 {
		confirmed, err := loadConfirmedInvestigationMembers(ctx, q, 0)
		if err != nil {
			return nil, err
		}
		nodes.confirmed = confirmed
	}
	return monitoredDispatchEntries(ctx, nodes, assignments)
}

// DispatchEntriesFrom uses the same address selectors inside an already initialized transaction.
func DispatchEntriesFrom(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, error) {
	entries, _, err := DispatchEntriesWithInvestigationMembersFrom(ctx, q)
	return entries, err
}

// Return ownership and effective investigation members from the same projection.
// A shared destination alone cannot admit members whose original source vanished.
func DispatchEntriesWithInvestigationMembersFrom(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, map[int64]InvestigationMembers, error) {
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	if active {
		return routeCatalog(ctx, q)
	}
	entries, err := legacyEntriesBeforeInvestigation(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	return investigationCatalog(ctx, q, entries)
}

// Original configured ownership, before investigation assignments split it.
func DispatchEntriesBeforeInvestigationFrom(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, error) {
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return nil, err
	}
	if active {
		entries, _, err := routeCatalog(ctx, q)
		return entries, err
	}
	return legacyEntriesBeforeInvestigation(ctx, q)
}

func legacyEntriesBeforeInvestigation(ctx context.Context, q DispatchQueryer) ([]DispatchEntry, error) {
	nodes, err := loadDispatchNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := projectScopedOrigins(ctx, q, nodes.addresses); err != nil {
		return nil, err
	}
	entries, err := configuredDispatchEntries(ctx, nodes.servers, nodes.addresses, nodes.insiders)
	if err != nil {
		return nil, err
	}
	origins, err := registrationOrigins(ctx, q, nodes)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].registration = origins[entries[i].Host]
	}
	return entries, nil
}

type dispatchNodes struct {
	servers     []map[string]any
	addresses   *nodeAddressSelector
	insiders    *insiderSelector
	independent []map[string]any
	confirmed   []int64
}

func loadDispatchNodes(ctx context.Context, q DispatchQueryer) (dispatchNodes, error) {
	addresses, err := loadNodeAddressSelectorFrom(ctx, q)
	if err != nil {
		return dispatchNodes{}, err
	}
	insiders, err := loadInsiderSelectorFrom(ctx, q)
	if err != nil {
		return dispatchNodes{}, err
	}
	addresses.indexEntryBranches()
	nodes := dispatchNodes{addresses: addresses, insiders: insiders}
	for _, table := range serverFetchTables {
		independentColumn := "FALSE"
		if table.serverType == "v2node" {
			independentColumn = "independent_entry"
		}
		rows, err := q.QueryContext(ctx, `SELECT id, host, COALESCE(group_id, ''), `+independentColumn+` FROM `+table.table+` WHERE "show" = 1 ORDER BY id ASC`)
		if err != nil {
			return dispatchNodes{}, fmt.Errorf("query dispatch node addresses: %w", err)
		}
		for rows.Next() {
			var id int64
			var host, permissions string
			var independent bool
			if err := rows.Scan(&id, &host, &permissions, &independent); err != nil {
				rows.Close()
				return dispatchNodes{}, err
			}
			node := map[string]any{"id": id, "host": host, "type": table.serverType, "group_id": permissions}
			if independent {
				nodes.independent = append(nodes.independent, node)
			} else {
				nodes.servers = append(nodes.servers, node)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return dispatchNodes{}, err
		}
	}
	return nodes, nil
}

// Scope only the monitor's physical address inventory. Investigation actions
// continue to use the group's original ownership and historical evidence.
func monitoredDispatchEntries(ctx context.Context, nodes dispatchNodes, assignments []InvestigationAssignment) ([]DispatchEntry, error) {
	scoped := map[int64]bool{}
	for _, a := range assignments {
		if a.OrdinaryAddressGroupID > 0 && a.OrdinaryHost != "" {
			scoped[a.OrdinaryAddressGroupID] = true
		}
	}
	if len(scoped) == 0 && len(nodes.addresses.fixedHosts) == 0 && len(nodes.independent) == 0 {
		base, err := configuredDispatchEntries(ctx, nodes.servers, nodes.addresses, nodes.insiders)
		if err != nil {
			return nil, err
		}
		current, _, err := investigationCatalogForAssignments(base, assignments)
		return current, err
	}
	partitions := map[int64][]map[string]any{}
	for _, server := range nodes.servers {
		group := nodes.addresses.bindings[nodeAddressServerKey(fmt.Sprint(server["type"]), mapInt64(server["id"]))]
		if !scoped[group] && nodes.addresses.fixedHosts[group] == "" {
			group = 0
		}
		partitions[group] = append(partitions[group], server)
	}
	result := map[string]*dispatchOwnership{}
	for group, servers := range partitions {
		if fixedHost := nodes.addresses.fixedHosts[group]; fixedHost != "" {
			addFixedDispatchOwnership(result, fixedHost, group, nodes.addresses, nodes.insiders)
		}
		base, err := configuredDispatchEntries(ctx, servers, nodes.addresses, nodes.insiders)
		if err != nil {
			return nil, err
		}
		if len(base) == 0 {
			continue
		}
		projected := make([]InvestigationAssignment, 0, len(assignments))
		for _, assignment := range assignments {
			assignment.Host = assignment.hostForAddressGroup(group)
			if assignment.Host != "" {
				projected = append(projected, assignment)
			}
		}
		entries, _, err := investigationCatalogForAssignments(base, projected)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			spans := make([]dispatchSpan, 0, len(e.UserIDs)+len(e.UserIDRanges))
			for _, raw := range e.UserIDs {
				id, _ := strconv.ParseInt(raw, 10, 64)
				spans = append(spans, dispatchSpan{id, id})
			}
			for _, raw := range e.UserIDRanges {
				if start, end, ok := userselector.ParseRange(raw); ok {
					spans = append(spans, dispatchSpan{start, end})
				}
			}
			for _, source := range e.Sources {
				addDispatchOwnership(result, e.Host, spans, source)
			}
		}
	}
	if len(nodes.independent) > 0 {
		addIndependentDispatchOwnership(result, nodes.independent, nodes.insiders, nodes.confirmed)
	}
	return dispatchOwnershipEntries(result), nil
}

// An override masks the ordinary selector but never creates a managed entrance.
// Subtract recipients before merging hosts so shared addresses keep their owners.
func insiderDispatchExclusions(insiders *insiderSelector) []dispatchSpan {
	var rules []nodeAddressRule
	if insiders != nil {
		for _, rule := range insiders.rules {
			rules = append(rules, rule.nodeAddressRule)
		}
	}
	_, excluded := dispatchRuleScopes(rules)
	return excluded
}

func addIndependentDispatchOwnership(result map[string]*dispatchOwnership, nodes []map[string]any, insiders *insiderSelector, confirmed []int64) {
	excluded := insiderDispatchExclusions(insiders)
	for _, id := range confirmed {
		excluded = append(excluded, dispatchSpan{id, id})
	}
	allowed := subtractDispatchSpans([]dispatchSpan{{1, math.MaxInt64}}, mergeDispatchSpans(excluded))
	for _, node := range nodes {
		addDispatchOwnership(result, fmt.Sprint(node["host"]), allowed, fmt.Sprintf("公共节点 %s #%v", node["type"], node["id"]))
	}
}

// Fixed entrances cover non-insiders whose managed nodes survive replacement.
func addFixedDispatchOwnership(result map[string]*dispatchOwnership, host string, group int64, addresses *nodeAddressSelector, insiders *insiderSelector) {
	excluded := insiderDispatchExclusions(insiders)
	scopes, _ := dispatchRuleScopes(addresses.rules[group])
	for _, scope := range scopes {
		if _, keep := dispatchManagedHost(scope.rule, host); !keep {
			excluded = append(excluded, scope.spans...)
		}
	}
	spans := subtractDispatchSpans([]dispatchSpan{{1, math.MaxInt64}}, mergeDispatchSpans(excluded))
	addDispatchOwnership(result, host, spans, fmt.Sprintf("节点地址组 #%d", group))
}

func configuredDispatchEntries(ctx context.Context, servers []map[string]any, addresses *nodeAddressSelector, insiders *insiderSelector) ([]DispatchEntry, error) {
	insiderCovered := insiderDispatchExclusions(insiders)
	entries := make(map[string]*dispatchOwnership)
	processed := map[int64][]dispatchSpan{}
	for _, server := range servers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		base, _ := server["host"].(string)
		var group int64
		var nodeRules []nodeAddressRule
		key := nodeAddressServerKey(fmt.Sprint(server["type"]), mapInt64(server["id"]))
		var paths entryBranches
		if addresses != nil {
			paths = addresses.paths
			group = addresses.bindings[key]
			// Fixed destinations are inventoried separately, never as origins.
			if addresses.fixedHosts[group] != "" {
				continue
			}
			nodeRules = addresses.rules[group]
		}
		// A group can serve many nodes. When a before-extra rule uses the
		// node's own address, its projection must still run for every node.
		addressCovered, cached := processed[group]
		if !cached {
			scopes, covered := dispatchRuleScopes(nodeRules)
			addressCovered = covered
			cacheable := true
			for _, scope := range scopes {
				host, keep := dispatchManagedHost(scope.rule, base)
				if keep {
					if len(scope.rule.ExtraNodes) > 0 {
						cacheable = false
					}
					label := fmt.Sprintf("节点地址规则 #%d", scope.rule.ID)
					if scope.rule.ID < 0 {
						label = fmt.Sprintf("地址组 #%d 成员归属", group)
					}
					source := int64(-1)
					if paths != nil {
						switch {
						case scope.rule.ID < 0:
							source = scope.rule.sourceID
						case len(scope.rule.ExtraNodes) > 0:
							source = paths.source(key, 0, base)
						default:
							source = paths.source(rulePath(scope.rule.ID), 0, host)
						}
					}
					addConfiguredOwnership(entries, host, subtractDispatchSpans(scope.spans, insiderCovered), label, source)
				}
			}
			if cacheable {
				processed[group] = addressCovered
			}
		}
		remaining := subtractDispatchSpans([]dispatchSpan{{1, math.MaxInt64}}, mergeDispatchSpans(append(append([]dispatchSpan{}, insiderCovered...), addressCovered...)))
		label := fmt.Sprintf("节点管理 %s #%v", server["type"], server["id"])
		if paths == nil {
			addDispatchOwnership(entries, base, remaining, label)
		} else {
			for slot, raw := range strings.Split(base, ",") {
				addConfiguredOwnership(entries, raw, remaining, label, paths.source(key, slot+1, base))
			}
		}
	}
	return dispatchOwnershipEntries(entries), nil
}

func dispatchOwnershipEntries(entries map[string]*dispatchOwnership) []DispatchEntry {
	result := make([]DispatchEntry, 0, len(entries))
	for host, ownership := range entries {
		for id, spans := range ownership.paths {
			ownership.paths[id] = mergeDispatchSpans(spans)
		}
		entry := DispatchEntry{paths: ownership.paths, Host: host, UserIDs: []string{}, UserIDRanges: []string{}, Sources: []string{}}
		for _, span := range mergeDispatchSpans(ownership.spans) {
			if span.start == span.end {
				entry.UserIDs = append(entry.UserIDs, strconv.FormatInt(span.start, 10))
			} else {
				entry.UserIDRanges = append(entry.UserIDRanges, fmt.Sprintf("%d-%d", span.start, span.end))
			}
		}
		for source := range ownership.sources {
			entry.Sources = append(entry.Sources, source)
		}
		sort.Strings(entry.Sources)
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Host < result[j].Host })
	return result
}

// Mirror Resolve/ResolveRule: all exact-ID matches precede all range matches;
// the first matching rule within each pass owns that portion of the ID space.
func dispatchRuleScopes(rules []nodeAddressRule) ([]dispatchRuleScope, []dispatchSpan) {
	result := make([]dispatchRuleScope, 0)
	var covered []dispatchSpan
	for pass := 0; pass < 2; pass++ {
		for _, rule := range rules {
			var spans []dispatchSpan
			if pass == 0 {
				for _, token := range rule.MatchUserIDs {
					for _, part := range strings.Split(token, ",") {
						id, err := strconv.ParseInt(strings.TrimSpace(strings.Trim(part, `"'`)), 10, 64)
						if err == nil && id > 0 {
							spans = append(spans, dispatchSpan{id, id})
						}
					}
				}
			} else {
				for _, token := range rule.MatchUserIDRanges {
					for _, part := range strings.Split(token, ",") {
						if start, end, ok := userselector.ParseRange(part); ok {
							spans = append(spans, dispatchSpan{start, end})
						}
					}
				}
			}
			spans = mergeDispatchSpans(spans)
			owned := subtractDispatchSpans(spans, covered)
			if len(owned) > 0 {
				result = append(result, dispatchRuleScope{rule, owned})
			}
			covered = mergeDispatchSpans(append(covered, spans...))
		}
	}
	return result, covered
}

type indexedDispatchRule struct {
	dispatchSpan
	rule nodeAddressRule
}

type dispatchRuleIndex []indexedDispatchRule

func indexDispatchRules(rules []nodeAddressRule) dispatchRuleIndex {
	scopes, _ := dispatchRuleScopes(rules)
	index := make(dispatchRuleIndex, 0)
	for _, scope := range scopes {
		for _, span := range scope.spans {
			index = append(index, indexedDispatchRule{span, scope.rule})
		}
	}
	sort.Slice(index, func(i, j int) bool { return index[i].start < index[j].start })
	return index
}

func (index dispatchRuleIndex) resolve(id int64) (nodeAddressRule, bool) {
	i := sort.Search(len(index), func(i int) bool { return index[i].end >= id })
	if i < len(index) && index[i].start <= id {
		return index[i].rule, true
	}
	return nodeAddressRule{}, false
}

// Extra nodes themselves are excluded. Respect whether their configured mode
// retains a managed node so replaced nodes do not reappear as monitored hosts.
func dispatchManagedHost(rule nodeAddressRule, base string) (string, bool) {
	if len(rule.ExtraNodes) > 0 {
		return base, rule.ExtraNodesPosition == subscribelink.PositionBefore
	}
	if rule.Host != "" {
		return rule.Host, true
	}
	return base, true
}

func addDispatchOwnership(entries map[string]*dispatchOwnership, config string, spans []dispatchSpan, source string) {
	addConfiguredOwnership(entries, config, spans, source, -1)
}

// -1 is the old catalog, 0 an intentionally unassigned branch. Do not let
// ownership on an attached node mask a direct address on a different node.
func addConfiguredOwnership(entries map[string]*dispatchOwnership, config string, spans []dispatchSpan, source string, path int64) {
	if len(spans) == 0 {
		return
	}
	// Conditional node-address values are inventoried without evaluating their
	// UA/plan/registration-day predicates, as requested by the monitor UI.
	for _, raw := range strings.Split(config, ",") {
		host := strings.TrimSpace(strings.SplitN(raw, "(", 2)[0])
		if address, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && address.Zone() == "" {
			host = address.String()
		} else {
			host = strings.ToLower(strings.TrimSuffix(host, "."))
		}
		if !addrutil.IsIPOrHostname(host) {
			continue
		}
		entry := entries[host]
		if entry == nil {
			entry = &dispatchOwnership{sources: make(map[string]struct{})}
			entries[host] = entry
		}
		if path >= 0 {
			if entry.paths == nil {
				entry.paths = map[int64][]dispatchSpan{}
			}
			entry.paths[path] = append(entry.paths[path], spans...)
		}
		entry.spans = append(entry.spans, spans...)
		entry.sources[source] = struct{}{}
	}
}

func mergeDispatchSpans(spans []dispatchSpan) []dispatchSpan {
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	result := make([]dispatchSpan, 0, len(spans))
	for _, span := range spans {
		if len(result) > 0 {
			last := &result[len(result)-1]
			if span.start <= last.end || (last.end < math.MaxInt64 && span.start == last.end+1) {
				if span.end > last.end {
					last.end = span.end
				}
				continue
			}
		}
		result = append(result, span)
	}
	return result
}

func subtractDispatchSpans(spans, excluded []dispatchSpan) []dispatchSpan {
	result := make([]dispatchSpan, 0)
	for _, span := range spans {
		start := span.start
		consumed := false
		for _, cut := range excluded {
			if cut.end < start {
				continue
			}
			if cut.start > span.end {
				break
			}
			if cut.start > start {
				result = append(result, dispatchSpan{start, cut.start - 1})
			}
			if cut.end >= span.end {
				consumed = true
				break
			}
			start = cut.end + 1
		}
		if !consumed && start <= span.end {
			result = append(result, dispatchSpan{start, span.end})
		}
	}
	return result
}
