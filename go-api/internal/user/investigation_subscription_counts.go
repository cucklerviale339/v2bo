package user

import (
	"context"
	"fmt"
	"strings"
)

// InvestigationSubscriptionCounts checks each eligible subscriber against the
// same node permissions, selectors and group overrides used by Servers.
func InvestigationSubscriptionCounts(ctx context.Context, q DispatchQueryer, now int64) (int, map[int64]map[int64]bool, error) {
	nodes, err := loadDispatchNodes(ctx, q)
	if err != nil {
		return 0, nil, err
	}
	insiderRules := make([]nodeAddressRule, 0, len(nodes.insiders.rules))
	for _, rule := range nodes.insiders.rules {
		insiderRules = append(insiderRules, rule.nodeAddressRule)
	}
	nodes.insiders.index = indexDispatchRules(insiderRules)
	nodes.addresses.indexes = make(map[int64]dispatchRuleIndex, len(nodes.addresses.rules))
	for id, rules := range nodes.addresses.rules {
		nodes.addresses.indexes[id] = indexDispatchRules(rules)
	}
	byPermission := make(map[int64][]map[string]any)
	useClient := false
	for _, node := range nodes.servers {
		for _, permission := range parseIDString(fmt.Sprint(node["group_id"])) {
			byPermission[permission] = append(byPermission[permission], node)
		}
		useClient = useClient || strings.Contains(fmt.Sprint(node["host"]), "(U")
	}
	assignments, err := LoadInvestigationAssignments(ctx, q, 0)
	if err != nil {
		return 0, nil, err
	}
	byUser := make(map[int64][]InvestigationAssignment)
	for _, assignment := range assignments {
		byUser[assignment.UserID] = append(byUser[assignment.UserID], assignment)
	}

	client := "''"
	if useClient {
		client = `COALESCE((SELECT l.user_agent FROM v2_subscribe_access_log l
WHERE l.user_id=u.id ORDER BY l.accessed_at DESC,l.id DESC LIMIT 1),'')`
	}
	rows, err := q.QueryContext(ctx, `SELECT u.id,COALESCE(u.group_id,0),u.plan_id,u.created_at,`+client+`
FROM v2_user u JOIN v2_plan p ON p.id=u.plan_id
WHERE u.plan_id>0 AND u.banned=0 AND u.transfer_enable>0 AND u.u::numeric+u.d<u.transfer_enable
AND (u.expired_at IS NULL OR u.expired_at<=0 OR u.expired_at>$1)`, now)
	if err != nil {
		return 0, nil, fmt.Errorf("load valid subscribers: %w", err)
	}
	defer rows.Close()
	siteCount := 0
	recipients := make(map[int64]map[int64]bool)
	for rows.Next() {
		var subscriber serverFetchUser
		var ua string
		if err := rows.Scan(&subscriber.ID, &subscriber.GroupID, &subscriber.PlanID, &subscriber.CreatedAt, &ua); err != nil {
			return 0, nil, err
		}
		siteCount++
		userAssignments := byUser[subscriber.ID]
		if len(userAssignments) == 0 {
			continue
		}
		for _, node := range byPermission[subscriber.GroupID] {
			item := map[string]any{"id": node["id"], "type": node["type"], "host": node["host"]}
			_, keep := resolveSubscriptionNode(item, nodes.addresses, nodes.insiders, userAssignments, subscriber, ua, now)
			route, assigned := item["host"].(InvestigationHost)
			if keep && assigned {
				if recipients[route.GroupID] == nil {
					recipients[route.GroupID] = make(map[int64]bool)
				}
				recipients[route.GroupID][subscriber.ID] = true
			}
		}
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
	}
	return siteCount, recipients, rows.Err()
}
