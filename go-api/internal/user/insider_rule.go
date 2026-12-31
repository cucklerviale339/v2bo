package user

import (
	"context"
	"fmt"
	"strings"

	"forest/go-api/internal/subscribelink"
)

// Query the stored confirmed roster independently of routing priority. A
// global assignment can replace a business route without clearing the finding.
func loadConfirmedInvestigationMembers(ctx context.Context, q DispatchQueryer, userID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.user_id
FROM v2_dispatch_investigation_member m
JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
WHERE g.active AND g.kind='confirmed' AND g.route_scope='business' AND ($1::bigint=0 OR m.user_id=$1)
UNION
SELECT m.user_id
FROM v2_dispatch_global_member m
JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
WHERE g.active AND g.kind='confirmed' AND g.route_scope='global' AND ($1::bigint=0 OR m.user_id=$1)`, userID)
	if err != nil {
		return nil, fmt.Errorf("query confirmed investigation members: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type insiderRule struct {
	nodeAddressRule
}
type insiderSelector struct {
	rules []insiderRule
	index dispatchRuleIndex
}

func (s *DBService) loadInsiderSelector(ctx context.Context) (*insiderSelector, error) {
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return nil, err
	}
	return loadInsiderSelectorFrom(ctx, s.db)
}

func loadInsiderSelectorFrom(ctx context.Context, q DispatchQueryer) (*insiderSelector, error) {
	return readInsiderSelector(ctx, q, false)
}

// The old path always excludes independent nodes on any match. Keep its
// projection unchanged, including for sites not yet converted.
func readInsiderSelector(ctx context.Context, q DispatchQueryer, scoped bool) (*insiderSelector, error) {
	query := `SELECT id, match_user_ids, match_user_id_ranges, host, extra_nodes, extra_nodes_position`
	if scoped {
		query += `, exclude_independent`
	}
	rows, err := q.QueryContext(ctx, query+` FROM v2_insider_rule WHERE enabled=1 ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query insider rules: %w", err)
	}
	defer rows.Close()
	selector := &insiderSelector{rules: make([]insiderRule, 0)}
	for rows.Next() {
		var rule insiderRule
		var ids, ranges, extrasRaw string
		fields := []any{&rule.ID, &ids, &ranges, &rule.Host, &extrasRaw, &rule.ExtraNodesPosition}
		if scoped {
			fields = append(fields, &rule.ExcludeIndependent)
		}
		if err := rows.Scan(fields...); err != nil {
			return nil, err
		}
		rule.Host = strings.TrimSpace(rule.Host)
		rule.MatchUserIDs = parseServerStringList(ids)
		rule.MatchUserIDRanges = parseServerStringList(ranges)
		rule.ExtraNodes, err = subscribelink.DecodeList(extrasRaw)
		if err != nil {
			return nil, err
		}
		rule.ExtraNodesPosition, err = subscribelink.NormalizePosition(rule.ExtraNodesPosition)
		if err != nil {
			return nil, err
		}
		rule.ExtraNodeSource = "insider"
		selector.rules = append(selector.rules, rule)
	}
	return selector, rows.Err()
}

func (s *insiderSelector) prepareIndex() {
	if s == nil || s.index != nil {
		return
	}
	rules := make([]nodeAddressRule, 0, len(s.rules))
	for _, rule := range s.rules {
		rules = append(rules, rule.nodeAddressRule)
	}
	s.index = indexDispatchRules(rules)
}

func (s *insiderSelector) Resolve(userID int64) (nodeAddressRule, bool) {
	if s == nil {
		return nodeAddressRule{}, false
	}
	if s.index != nil {
		return s.index.resolve(userID)
	}
	for _, rule := range s.rules {
		if rule.matchesExplicitUserID(userID) {
			return rule.nodeAddressRule, true
		}
	}
	for _, rule := range s.rules {
		if rule.matchesUserIDRange(userID) {
			return rule.nodeAddressRule, true
		}
	}
	return nodeAddressRule{}, false
}

func applyInsiderSelection(item map[string]any, selector *insiderSelector, userID int64) (*nodeAddressRule, bool, bool) {
	rule, matched := selector.Resolve(userID)
	if !matched {
		return nil, true, false
	}
	if rule.Host != "" {
		item["host"] = AddressGroupHost(rule.Host)
	}
	if len(rule.ExtraNodes) == 0 {
		return nil, true, true
	}
	return &rule, rule.ExtraNodesPosition == subscribelink.PositionBefore, true
}
