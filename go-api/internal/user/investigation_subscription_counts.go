package user

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"forest/go-api/internal/platform/postgres"
)

// InvestigationSubscriptionCounts checks each eligible subscriber against the
// same node permissions, selectors and group overrides used by Servers.
func InvestigationSubscriptionCounts(ctx context.Context, q DispatchQueryer, now int64) (int, map[int64]map[int64]bool, error) {
	return investigationSubscriptions(ctx, q, now, nil, nil, nil, false)
}

// Skip unrelated accounts in a focused roster. Keep every competing selector
// and assignment for each selected account so precedence is unchanged.
func InvestigationRosterCounts(ctx context.Context, q DispatchQueryer, now int64, users []int64) (int, map[int64]map[int64]bool, error) {
	selected := make(map[int64]bool, len(users))
	for _, id := range users {
		selected[id] = true
	}
	return investigationSubscriptions(ctx, q, now, nil, nil, selected, false)
}

// EntryRoute keeps the exact selector that won for this ordinary node. The
// caller can compare the whole effective result without reading subscription
// credentials, rendering a client response or producing delivery receipts.
type EntryRoute struct {
	User, Address, Root, Group, Round, Ordinary int64
	Node, Origin, Host                          string
	Version                                     int64  `json:",omitempty"`
	Reason                                      string `json:",omitempty"`
	Private                                     bool   `json:"-"`
}

func EntryRoutes(ctx context.Context, q DispatchQueryer, now int64) ([]EntryRoute, error) {
	return EntryRoutesWithReasons(ctx, q, now, nil)
}

// RegistrationRoutes is for origin-level membership checks. Equivalent
// nodes share permission, address group, expression and published bindings.
// Keep one representative instead of expanding every user into every node.
func RegistrationRoutes(ctx context.Context, q DispatchQueryer, now int64) ([]EntryRoute, error) {
	return entryRoutes(ctx, q, now, nil, nil, true)
}

// Populate omission reasons in the same resolution pass. A missing permission
// is different from a permitted node hidden by a selector or a replacement.
func EntryRoutesWithReasons(ctx context.Context, q DispatchQueryer, now int64, omitted map[int64]string) ([]EntryRoute, error) {
	return entryRoutes(ctx, q, now, omitted, nil, false)
}

// EntryRoutesForUsers is for inspecting a legacy allocation. Empty even
// when ids is nil, so an empty group never falls back to a site-wide scan.
func EntryRoutesForUsers(ctx context.Context, q DispatchQueryer, now int64, omitted map[int64]string, ids []int64) ([]EntryRoute, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	selected := make(map[int64]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	return entryRoutes(ctx, q, now, omitted, selected, false)
}

func entryRoutes(ctx context.Context, q DispatchQueryer, now int64, omitted map[int64]string, selected map[int64]bool, compact bool) ([]EntryRoute, error) {
	var routes []EntryRoute
	_, _, err := investigationSubscriptions(ctx, q, now, &routes, omitted, selected, compact)
	if err != nil {
		return nil, err
	}
	if len(routes) == 0 {
		return nil, nil
	}
	sort.Slice(routes, func(i, j int) bool {
		x, y := routes[i], routes[j]
		if x.User != y.User {
			return x.User < y.User
		}
		return x.Node < y.Node
	})
	return routes, nil
}

// For an ordinary node, permissions, address binding and the original host
// expression determine selection. Evaluate identical inputs once per user,
// then emit each node key separately for delivery and recovery comparisons.
type subscriptionNodeSet struct {
	node    map[string]any
	address int64
	keys    []string
}

func subscriptionNodesByPermission(nodes dispatchNodes) (map[int64][]subscriptionNodeSet, bool) {
	type key struct {
		permission, address int64
		kind, expression    string
		class               int
	}
	result := make(map[int64][]subscriptionNodeSet)
	index := make(map[key]int)
	useClient := false
	for _, node := range nodes.servers {
		kind, expression := fmt.Sprint(node["type"]), fmt.Sprint(node["host"])
		id := nodeAddressServerKey(kind, mapInt64(node["id"]))
		address := nodes.addresses.bindings[id]
		useClient = useClient || strings.Contains(expression, "(U")
		for _, permission := range parseIDString(fmt.Sprint(node["group_id"])) {
			k := key{permission, address, kind, expression, nodes.addresses.pathClass[id]}
			i, exists := index[k]
			if !exists {
				i = len(result[permission])
				index[k] = i
				result[permission] = append(result[permission], subscriptionNodeSet{node: node, address: address})
			}
			set := &result[permission][i]
			set.keys = append(set.keys, id)
		}
	}
	return result, useClient
}

func investigationSubscriptions(ctx context.Context, q DispatchQueryer, now int64, capture *[]EntryRoute, omitted map[int64]string, selected map[int64]bool, compact bool) (int, map[int64]map[int64]bool, error) {
	active, err := postgres.RoutingActive(ctx, q)
	if err != nil {
		return 0, nil, err
	}
	if active {
		return routeSubscriptionCounts(ctx, q, now, capture, omitted, selected)
	}
	nodes, err := loadDispatchNodes(ctx, q)
	if err != nil {
		return 0, nil, err
	}
	nodes.insiders.prepareIndex()
	nodes.addresses.indexes = make(map[int64]dispatchRuleIndex, len(nodes.addresses.rules))
	for id, rules := range nodes.addresses.rules {
		nodes.addresses.indexes[id] = indexDispatchRules(rules)
	}
	byPermission, useClient := subscriptionNodesByPermission(nodes)
	if compact {
		for _, sets := range byPermission {
			for i := range sets {
				sets[i].keys = sets[i].keys[:1]
			}
		}
	}
	client := lastSubscriptionClient(useClient)
	where, args := validSubscriberSQL, []any{now}
	// Roster counters also need the site total. A detail route projection
	// only needs the selected subscribers and their latest client.
	if selected != nil && capture != nil {
		only := make([]int64, 0, len(selected))
		for id := range selected {
			only = append(only, id)
		}
		where += " AND u.id=ANY($2::bigint[])"
		args = append(args, only)
	}
	rows, err := q.QueryContext(ctx, `SELECT u.id,COALESCE(u.group_id,0),u.plan_id,u.created_at,`+client+`
FROM v2_user u JOIN v2_plan p ON p.id=u.plan_id
WHERE `+where, args...)
	if err != nil {
		return 0, nil, fmt.Errorf("load valid subscribers: %w", err)
	}
	defer rows.Close()
	siteCount := 0
	type account struct {
		serverFetchUser
		ua string
	}
	var accounts []account
	ids := make([]int64, 0)
	capacity := 0
	recipients := make(map[int64]map[int64]bool)
	for rows.Next() {
		var subscriber serverFetchUser
		var ua string
		if err := rows.Scan(&subscriber.ID, &subscriber.GroupID, &subscriber.PlanID, &subscriber.CreatedAt, &ua); err != nil {
			return 0, nil, err
		}
		siteCount++
		if selected != nil && !selected[subscriber.ID] {
			continue
		}
		accounts = append(accounts, account{subscriber, ua})
		ids = append(ids, subscriber.ID)
		if capture != nil && capacity < 200000 {
			for _, set := range byPermission[subscriber.GroupID] {
				capacity += len(set.keys)
			}
		}
	}
	if err = rows.Err(); err != nil {
		return 0, nil, err
	}
	if err = rows.Close(); err != nil {
		return 0, nil, err
	}
	assignments, err := queryInvestigationAssignments(ctx, q, 0, nil, 0, false, ids)
	if err != nil {
		return 0, nil, err
	}
	byUser := make(map[int64][]InvestigationAssignment, len(ids))
	for _, assignment := range assignments {
		byUser[assignment.UserID] = append(byUser[assignment.UserID], assignment)
	}
	if capture != nil && *capture == nil && capacity > 0 {
		*capture = make([]EntryRoute, 0, capacity)
	}
	for _, row := range accounts {
		subscriber, ua := row.serverFetchUser, row.ua
		userAssignments := byUser[subscriber.ID]
		if capture == nil && len(userAssignments) == 0 {
			continue
		}
		before := 0
		if omitted != nil && capture != nil {
			before = len(*capture)
		}
		var extras map[string]bool
		for _, set := range byPermission[subscriber.GroupID] {
			node := set.node
			item := map[string]any{"id": node["id"], "type": node["type"], "host": node["host"]}
			extra, keep, hit := resolveSubscriptionNodeMatch(item, nodes.addresses, nodes.insiders, userAssignments, subscriber, ua, now)
			// A replacement rule may suppress every managed node. Mirror the
			// subscription's once-per-rule extra nodes without retaining their links.
			if capture != nil && extra != nil {
				key := fmt.Sprintf("%s:%d", extra.ExtraNodeSource, extra.ID)
				if !extras[key] {
					if extras == nil {
						extras = map[string]bool{}
					}
					extras[key] = true
					address := set.address
					for i, n := range appendNodeAddressExtraNodes(nil, []nodeAddressRule{*extra}) {
						host := NormalizeDispatchHost(fmt.Sprint(n["host"]))
						if host != "" && host != "<nil>" {
							*capture = append(*capture, EntryRoute{User: subscriber.ID, Address: address, Host: host, Reason: "规则附加节点", Node: fmt.Sprintf("extra/%s/%d", key, i+1), Private: extra.ExtraNodeSource == "insider"})
						}
					}
				}
			}
			if capture != nil && keep {
				r := EntryRoute{User: subscriber.ID, Address: set.address, Host: NormalizeDispatchHost(fmt.Sprint(item["host"]))}
				if hit != nil {
					r.Group, r.Root, r.Origin, r.Round, r.Version = hit.GroupID, hit.RootID, hit.OriginHost, hit.Generation, hit.RelationVersion
					if hit.OrdinaryHost != "" {
						r.Ordinary = hit.OrdinaryRevision
					}
				}
				if hit == nil {
					_, inside := nodes.insiders.Resolve(subscriber.ID)
					_, direct := item["host"].(AddressGroupHost)
					switch {
					case independentV2Node(fmt.Sprint(node["type"]), item):
						r.Reason = "独立节点"
					case inside:
						r.Reason, r.Private = "专用规则", true
					case nodes.addresses.fixedHostForNode(fmt.Sprint(node["type"]), mapInt64(node["id"])) != "":
						r.Reason = "统一入口"
					case direct:
						r.Reason = "基础规则直发"
					default:
						r.Reason = "节点原址"
					}
				}
				for _, key := range set.keys {
					r.Node = key
					*capture = append(*capture, r)
				}
			}
			route, assigned := item["host"].(InvestigationHost)
			if keep && assigned {
				if recipients[route.GroupID] == nil {
					recipients[route.GroupID] = make(map[int64]bool)
				}
				recipients[route.GroupID][subscriber.ID] = true
			}
		}
		if omitted != nil && capture != nil && len(*capture) == before {
			reason := "节点被规则隐藏或替换"
			if len(nodes.servers) == 0 {
				reason = "没有已启用的节点"
			} else if len(byPermission[subscriber.GroupID]) == 0 {
				reason = "没有可见节点权限"
			}
			omitted[subscriber.ID] = reason
		}
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
	}
	return siteCount, recipients, nil
}

func AddressValidSQL() string { return validSubscriberSQL }

const validSubscriberSQL = `u.plan_id>0 AND u.banned=0 AND u.transfer_enable>0 AND u.u::numeric+u.d<u.transfer_enable
AND (u.expired_at IS NULL OR u.expired_at<=0 OR u.expired_at>$1)`

func lastSubscriptionClient(needed bool) string {
	if !needed {
		return "''"
	}
	return `COALESCE((SELECT l.user_agent FROM v2_subscribe_access_log l
WHERE l.user_id=u.id ORDER BY l.accessed_at DESC,l.id DESC LIMIT 1),'')`
}
