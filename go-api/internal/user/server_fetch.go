package user

import (
	"context"
	"crypto/md5"
	crand "crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"forest/go-api/internal/subscribelink"
)

type serverFetchUser struct {
	ID             int64
	GroupID        int64
	PlanID         int64
	TransferEnable int64
	Banned         int64
	CreatedAt      int64
	ExpiredAt      sql.NullInt64
}

type serverFetchTable struct {
	serverType         string
	table              string
	lastCheckKeyPrefix string
	randomizePort      bool
	inheritCreatedAt   bool
}

var (
	serverFetchTables = []serverFetchTable{
		{serverType: "shadowsocks", table: "v2_server_shadowsocks", lastCheckKeyPrefix: "SERVER_SHADOWSOCKS_LAST_CHECK_AT_", randomizePort: true, inheritCreatedAt: true},
		{serverType: "vmess", table: "v2_server_vmess", lastCheckKeyPrefix: "SERVER_VMESS_LAST_CHECK_AT_", randomizePort: true},
		{serverType: "trojan", table: "v2_server_trojan", lastCheckKeyPrefix: "SERVER_TROJAN_LAST_CHECK_AT_", randomizePort: true},
		{serverType: "tuic", table: "v2_server_tuic", lastCheckKeyPrefix: "SERVER_TUIC_LAST_CHECK_AT_", inheritCreatedAt: true},
		{serverType: "hysteria", table: "v2_server_hysteria", lastCheckKeyPrefix: "SERVER_HYSTERIA_LAST_CHECK_AT_", inheritCreatedAt: true},
		{serverType: "vless", table: "v2_server_vless", lastCheckKeyPrefix: "SERVER_VLESS_LAST_CHECK_AT_", randomizePort: true},
		{serverType: "anytls", table: "v2_server_anytls", lastCheckKeyPrefix: "SERVER_ANYTLS_LAST_CHECK_AT_", randomizePort: true, inheritCreatedAt: true},
		{serverType: "v2node", table: "v2_server_v2node", lastCheckKeyPrefix: "SERVER_V2NODE_LAST_CHECK_AT_", inheritCreatedAt: true},
	}

	serverFetchUAWithRangePattern = regexp.MustCompile(`^(.+?)\(U(.+?)(\d+)-(\d+)\)$`)
	serverFetchUAPattern          = regexp.MustCompile(`^(.+?)\(U([^)]+)\)$`)
	serverFetchPlanPattern        = regexp.MustCompile(`^(.+?)\(P(\d+)-(\d+)\)$`)
	serverFetchDayRangePattern    = regexp.MustCompile(`^(.+?)\(D(\d+)-(\d+)\)$`)
	serverFetchDayGTPathern       = regexp.MustCompile(`^(.+?)\(D>(\d+)\)$`)
	serverFetchDayLEPattern       = regexp.MustCompile(`^(.+?)\(D<=(\d+)\)$`)
	serverFetchDayShortPattern    = regexp.MustCompile(`^(.+?)\(D(\d+)\)$`)
	serverFetchUserRangePattern   = regexp.MustCompile(`^(.+?)\((\d+)-(\d+)\)$`)
)

func (s *DBService) legacyServers(ctx context.Context, tx *sql.Tx, userID int64, ua string, now int64) ([]map[string]any, error) {
	userRow, err := loadServerFetchUserFrom(ctx, tx, userID, nil)
	if err != nil {
		return nil, err
	}
	if !knowledgeUserAvailable(userRow.Banned, userRow.TransferEnable, userRow.ExpiredAt, now) {
		return []map[string]any{}, nil
	}

	addressSelector, err := loadNodeAddressSelectorFrom(ctx, tx)
	if err != nil {
		return nil, err
	}
	insiderRules, err := loadInsiderSelectorFrom(ctx, tx)
	if err != nil {
		return nil, err
	}
	assignments, err := loadInvestigationAssignments(ctx, tx, userID, nil, 0)
	if err != nil {
		return nil, err
	}

	var visible []routeServerRow
	var checkKeys []string
	_, excludeIndependent := insiderRules.Resolve(userID)
	inside := excludeIndependent
	checkedIndependent := excludeIndependent
	for _, table := range serverFetchTables {
		rows, err := queryServerFetchRows(ctx, tx, table)
		if err != nil {
			return nil, err
		}

		byID := make(map[int64]map[string]any, len(rows))
		for _, row := range rows {
			byID[mapInt64(row["id"])] = row
		}

		for _, row := range rows {
			independent := independentV2Node(table.serverType, row)
			if independent && !checkedIndependent {
				confirmed, err := loadConfirmedInvestigationMembers(ctx, tx, userID)
				if err != nil {
					return nil, err
				}
				excludeIndependent = len(confirmed) > 0
				checkedIndependent = true
			}
			if independent && excludeIndependent {
				continue
			}
			if !independent && !serverGroupAllowed(parseIDString(fmt.Sprint(row["group_id"])), userRow.GroupID) {
				continue
			}
			visible = append(visible, routeServerRow{table, row, byID})
			id := mapInt64(row["parent_id"])
			if id <= 0 {
				id = mapInt64(row["id"])
			}
			checkKeys = append(checkKeys, table.lastCheckKeyPrefix+strconv.FormatInt(id, 10))
		}
	}
	// Avoid an extra pool connection (and one query per node) while a
	// repeatable-read transaction owns the request's connection.
	checks, err := loadServerChecks(ctx, tx, checkKeys, now)
	if err != nil {
		return nil, err
	}
	servers := make([]map[string]any, 0, len(visible))
	for _, v := range visible {
		item, err := s.normalizeServerWithChecks(ctx, v.table, v.row, v.byID, checks)
		if err != nil {
			return nil, err
		}
		if NormalizeRoutePort(item) != 0 {
			servers = append(servers, item)
		}
	}

	sort.SliceStable(servers, func(i, j int) bool {
		leftSort, leftOK := serverSortValue(servers[i]["sort"])
		rightSort, rightOK := serverSortValue(servers[j]["sort"])
		switch {
		case leftOK && rightOK && leftSort != rightSort:
			return leftSort < rightSort
		case leftOK != rightOK:
			return leftOK
		}
		return mapInt64(servers[i]["id"]) < mapInt64(servers[j]["id"])
	})

	filtered := make([]map[string]any, 0, len(servers))
	matchedExtraRules := make([]nodeAddressRule, 0)
	matchedExtraRuleIDs := make(map[string]struct{})
	for _, item := range servers {
		extraRule, keepManagedNode := resolveSubscriptionNode(item, addressSelector, insiderRules, assignments, userRow, ua, now)
		traceSelection(ctx, addressSelector, userRow, item, inside, extraRule, keepManagedNode)
		if extraRule != nil {
			ruleKey := fmt.Sprintf("%s:%d", extraRule.ExtraNodeSource, extraRule.ID)
			if _, exists := matchedExtraRuleIDs[ruleKey]; !exists {
				matchedExtraRuleIDs[ruleKey] = struct{}{}
				matchedExtraRules = append(matchedExtraRules, *extraRule)
			}
		}
		if !keepManagedNode {
			continue
		}
		delete(item, "independent_entry")

		lastCheckAt := mapInt64(item["last_check_at"])
		isOnline := int64(0)
		if now-300 <= lastCheckAt {
			isOnline = 1
		}
		item["is_online"] = isOnline
		item["cache_key"] = fmt.Sprintf("%s-%d-%v-%d-%s", item["type"], mapInt64(item["id"]), item["updated_at"], isOnline, strings.TrimSpace(fmt.Sprint(item["host"])))
		filtered = append(filtered, item)
	}

	return appendNodeAddressExtraNodes(filtered, matchedExtraRules), nil
}

func independentV2Node(serverType string, item map[string]any) bool {
	independent, _ := item["independent_entry"].(bool)
	return serverType == "v2node" && independent
}

func resolveSubscriptionNode(item map[string]any, addresses *nodeAddressSelector, insiders *insiderSelector, assignments []InvestigationAssignment, user serverFetchUser, ua string, now int64) (*nodeAddressRule, bool) {
	extra, keep, _ := resolveSubscriptionNodeMatch(item, addresses, insiders, assignments, user, ua, now)
	return extra, keep
}

// Keep the winning assignment with the decision. One group can hold several
// distinct origins for the same user, even when their final host is identical.
func resolveSubscriptionNodeMatch(item map[string]any, addresses *nodeAddressSelector, insiders *insiderSelector, assignments []InvestigationAssignment, user serverFetchUser, ua string, now int64) (*nodeAddressRule, bool, *InvestigationAssignment) {
	serverType, serverID := fmt.Sprint(item["type"]), mapInt64(item["id"])
	if independentV2Node(serverType, item) {
		extra, keep := applyNodeAddressSelection(item, nil, user, ua, now)
		return extra, keep, nil
	}
	key := nodeAddressServerKey(serverType, serverID)
	var addr, source int64
	var paths entryBranches
	if addresses != nil {
		addr = addresses.bindings[key]
		paths = addresses.paths
	}
	extraRule, keep, matched := applyInsiderSelection(item, insiders, user.ID)
	// A specified global host is final. Neither a wildcard feedback group
	// nor an origin equal to this host may take it over or claim a receipt.
	// An append-only rule without a host keeps its previous behavior.
	if _, specified := item["host"].(AddressGroupHost); matched && specified {
		return extraRule, keep, nil
	}
	if !matched {
		// Account permissions and independent nodes were resolved by the caller.
		// A migrated member follows the same relation through moves and IP changes.
		// Fixed entry and global overrides retain their original precedence.
		if addresses != nil {
			for i := range assignments {
				a := &assignments[i]
				if a.UserID != user.ID || !a.isBound(addr) {
					continue
				}
				if fixed := addresses.fixedHosts[addr]; fixed != "" {
					item["host"] = AddressGroupHost(fixed)
					return nil, true, nil
				}
				if entry := a.hostForAddressGroup(addr); entry != "" {
					applyAssignmentHost(item, *a, addr, entry)
					return nil, true, a
				}
			}
		}
		extraRule, keep, source = applyNodeAddressBranch(item, addresses, user, ua, now, key)
	} else if keep && paths != nil {
		original, _ := item["host"].(string)
		source = paths.source(key, 0, original)
	}
	if !keep {
		return extraRule, false, nil
	}
	// The fixed entrance is an address-group override. An insider match
	// bypasses that layer, including when it retains the managed node.
	if fixedHost := addresses.fixedHostForNode(serverType, serverID); !matched && fixedHost != "" {
		item["host"] = AddressGroupHost(fixedHost)
		return extraRule, true, nil
	}
	if paths != nil {
		return extraRule, true, applyEntrySource(item, assignments, user.ID, addr, source)
	}
	// Legacy reader only until a complete path manifest is published.
	assignment := applyInvestigationAssignment(item, assignments, addr)
	return extraRule, true, assignment
}

func applyNodeAddressSelection(item map[string]any, selector *nodeAddressSelector, user serverFetchUser, ua string, now int64) (*nodeAddressRule, bool) {
	extra, keep, _ := applyNodeAddressBranch(item, selector, user, ua, now, nodeAddressServerKey(fmt.Sprint(item["type"]), mapInt64(item["id"])))
	return extra, keep
}

func applyNodeAddressBranch(item map[string]any, selector *nodeAddressSelector, user serverFetchUser, ua string, now int64, key string) (*nodeAddressRule, bool, int64) {
	hostValue, ok := item["host"].(string)
	if !ok {
		return nil, true, 0
	}
	var paths entryBranches
	if selector != nil {
		paths = selector.paths
	}
	if rule, matched := selector.ResolveRule(fmt.Sprint(item["type"]), mapInt64(item["id"]), user); matched {
		if len(rule.ExtraNodes) > 0 {
			return &rule, rule.ExtraNodesPosition == subscribelink.PositionBefore, paths.source(key, 0, hostValue)
		}
		item["host"] = AddressGroupHost(rule.Host)
		var source int64
		if paths != nil {
			source = paths.source(rulePath(rule.ID), 0, rule.Host)
		}
		return nil, true, source
	}
	host, slot, hostOK := selectServerHostBranch(hostValue, user, ua, now)
	if !hostOK {
		return nil, false, 0
	}
	item["host"] = host
	return nil, true, paths.source(key, slot+1, hostValue)
}

func appendNodeAddressExtraNodes(servers []map[string]any, rules []nodeAddressRule) []map[string]any {
	if len(rules) == 0 {
		return servers
	}

	before := make([]map[string]any, 0)
	replacements := make([]map[string]any, 0)
	for _, rule := range rules {
		for index, raw := range rule.ExtraNodes {
			extra, err := subscribelink.Parse(raw)
			if err != nil {
				continue
			}
			idBase := rule.ID
			if rule.ExtraNodeSource == "insider" {
				idBase += 3_000_000_000
			}
			extra["id"] = -((idBase * 1000) + int64(index+1))
			extra["node_address_rule_id"] = rule.ID
			if rule.ExtraNodesPosition == subscribelink.PositionBefore {
				before = append(before, extra)
			} else {
				replacements = append(replacements, extra)
			}
		}
	}

	beforeSort := nodeAddressExtraNodeSortStart(servers, subscribelink.PositionBefore, len(before))
	for index, extra := range before {
		extra["sort"] = beforeSort + int64(index)
	}
	replacementSort := nodeAddressExtraNodeSortStart(servers, subscribelink.PositionReplace, len(replacements))
	for index, extra := range replacements {
		extra["sort"] = replacementSort + int64(index)
	}

	result := make([]map[string]any, 0, len(before)+len(servers)+len(replacements))
	result = append(result, before...)
	result = append(result, servers...)
	result = append(result, replacements...)
	return result
}

func nodeAddressExtraNodeSortStart(servers []map[string]any, position string, count int) int64 {
	if count <= 0 {
		return 0
	}

	var bound int64
	found := false
	for _, server := range servers {
		value, ok := serverSortValue(server["sort"])
		if !ok {
			continue
		}
		if !found {
			bound = value
			found = true
			continue
		}
		if position == subscribelink.PositionBefore && value < bound {
			bound = value
		}
		if position != subscribelink.PositionBefore && value > bound {
			bound = value
		}
	}

	delta := int64(count)
	if position == subscribelink.PositionBefore {
		if !found {
			return -delta
		}
		if bound < math.MinInt64+delta {
			return math.MinInt64
		}
		return bound - delta
	}
	if !found {
		return 1
	}
	if bound > math.MaxInt64-delta {
		return math.MaxInt64 - delta + 1
	}
	return bound + 1
}

func (s *DBService) loadServerFetchUser(ctx context.Context, userID int64) (serverFetchUser, error) {
	return loadServerFetchUserFrom(ctx, s.db, userID, nil)
}

func loadServerFetchUserFrom(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID int64, restricted *bool) (serverFetchUser, error) {
	var row serverFetchUser
	var (
		groupID sql.NullInt64
		planID  sql.NullInt64
	)
	query := `SELECT id, group_id, plan_id, transfer_enable, banned, created_at, expired_at`
	fields := []any{
		&row.ID,
		&groupID,
		&planID,
		&row.TransferEnable,
		&row.Banned,
		&row.CreatedAt,
		&row.ExpiredAt,
	}
	if restricted != nil {
		query += `, EXISTS(SELECT 1 FROM v2_entry_restriction x WHERE x.user_id=$1 AND x.released_at=0)`
		fields = append(fields, restricted)
	}
	err := q.QueryRowContext(ctx, query+`
FROM v2_user
WHERE id = $1
LIMIT 1`, userID).Scan(fields...)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return serverFetchUser{}, ErrNotFound
		}
		return serverFetchUser{}, fmt.Errorf("query server fetch user: %w", err)
	}
	row.ExpiredAt = normalizeNullableExpiry(row.ExpiredAt)
	if planID.Valid {
		row.PlanID = planID.Int64
	}
	if groupID.Valid {
		row.GroupID = groupID.Int64
	}
	return row, nil
}

func queryServerFetchRows(ctx context.Context, q DispatchQueryer, table serverFetchTable) ([]map[string]any, error) {
	rows, err := queryRowsAsMapsFrom(ctx, q, `SELECT *
FROM `+table.table+`
WHERE "show" = 1
ORDER BY sort ASC NULLS LAST, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query %s servers: %w", table.serverType, err)
	}
	return rows, nil
}

func (s *DBService) normalizeServerFetchRow(ctx context.Context, table serverFetchTable, row map[string]any, byID map[int64]map[string]any) (map[string]any, error) {
	return s.normalizeServerWithChecks(ctx, table, row, byID, nil)
}

func (s *DBService) normalizeServerWithChecks(ctx context.Context, table serverFetchTable, row map[string]any, byID map[int64]map[string]any, checks map[string]int64) (map[string]any, error) {
	item := copyStringAnyMap(row)
	delete(item, "ddns_settings")
	item["type"] = table.serverType
	item["group_id"] = parseIDString(fmt.Sprint(item["group_id"]))
	item["route_id"] = parseIDString(fmt.Sprint(item["route_id"]))
	tags := parseServerStringList(fmt.Sprint(item["tags"]))
	if len(tags) > 0 {
		item["tags"] = tags
	} else {
		delete(item, "tags")
	}

	for _, key := range []string{
		"obfs_settings",
		"network_settings",
		"tls_settings",
		"encryption_settings",
		"networkSettings",
		"tlsSettings",
		"dnsSettings",
		"ruleSettings",
		"padding_scheme",
	} {
		if value, ok := item[key]; ok {
			item[key] = decodeServerJSONValue(value)
		}
	}

	parentID := mapInt64(item["parent_id"])
	lastCheckID := mapInt64(item["id"])
	if parentID > 0 {
		lastCheckID = parentID
		if table.inheritCreatedAt {
			if parent, ok := byID[parentID]; ok {
				item["created_at"] = parent["created_at"]
			}
		}
	}

	lastCheckAt := checks[table.lastCheckKeyPrefix+strconv.FormatInt(lastCheckID, 10)]
	if checks == nil {
		var err error
		lastCheckAt, err = s.serverFetchLastCheckAt(ctx, table.lastCheckKeyPrefix, lastCheckID)
		if err != nil {
			return nil, err
		}
	}
	item["last_check_at"] = lastCheckAt

	if table.randomizePort {
		if port, ok := serverPortRange(item["port"]); ok {
			if randomPort, randomOK := randomPortInRange(port); randomOK {
				item["port"] = randomPort
			}
		}
	}

	switch table.serverType {
	case "shadowsocks":
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(item["obfs"])), "http") {
			if settings, ok := item["obfs_settings"].(map[string]any); ok {
				if host, ok := settings["host"]; ok {
					item["obfs-host"] = host
				}
				if path, ok := settings["path"]; ok {
					item["obfs-path"] = path
				}
			}
		}
	case "hysteria":
		item["server_key"] = serverFetchServerKey(mapInt64(item["created_at"]), 16)
	case "vless", "v2node":
		item["tls_settings"] = stripPrivateKey(item["tls_settings"])
		item["encryption_settings"] = stripPrivateKey(item["encryption_settings"])
	}

	return item, nil
}

func (s *DBService) serverFetchLastCheckAt(ctx context.Context, prefix string, serverID int64) (int64, error) {
	if prefix == "" || serverID <= 0 {
		return 0, nil
	}
	raw, ok, err := s.kvGet(ctx, prefix+strconv.FormatInt(serverID, 10))
	if err != nil {
		return 0, fmt.Errorf("query %s last_check_at: %w", prefix, err)
	}
	if !ok {
		return 0, nil
	}
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, nil
	}
	return value, nil
}

func parseServerHostByCondition(hostConfig string, user serverFetchUser, ua string, now int64) (string, bool) {
	host, _, ok := selectServerHostBranch(hostConfig, user, ua, now)
	return host, ok
}

// A node can put its ID ranges before D30. New registrations still use D30,
// with the original slot so that published group bindings remain valid.
func selectServerHostBranch(hostConfig string, user serverFetchUser, ua string, now int64) (string, int, bool) {
	hostConfig = strings.TrimSpace(hostConfig)
	if hostConfig == "" {
		return "", -1, false
	}

	hosts := strings.Split(hostConfig, ",")
	defaultHost, fallback := "", -1
	hasConditional := false
	registrationDays := int64(-1)
	if user.CreatedAt > 0 && now >= user.CreatedAt {
		registrationDays = (now - user.CreatedAt) / 86400
		if registrationDays <= 30 && strings.Contains(hostConfig, "(D") {
			if branch, ok := registrationBranches(hosts); ok {
				return branch.host, branch.young, true
			}
		}
	}

	for slot, rawHost := range hosts {
		host := strings.TrimSpace(rawHost)
		if host == "" {
			continue
		}

		// Plain defaults are last-wins. All supported conditions require
		// parentheses, so avoid matching every pattern against plain hosts.
		if !strings.Contains(host, "(") || !strings.HasSuffix(host, ")") {
			defaultHost, fallback = host, slot
			continue
		}
		if matches := serverFetchUAWithRangePattern.FindStringSubmatch(host); len(matches) == 5 {
			hasConditional = true
			if serverFetchUAHit(matches[2], ua) {
				minID, _ := strconv.ParseInt(matches[3], 10, 64)
				maxID, _ := strconv.ParseInt(matches[4], 10, 64)
				if user.ID >= minID && user.ID <= maxID {
					return strings.TrimSpace(matches[1]), slot, true
				}
			}
			continue
		}

		if matches := serverFetchUAPattern.FindStringSubmatch(host); len(matches) == 3 {
			hasConditional = true
			if serverFetchUAHit(matches[2], ua) {
				return strings.TrimSpace(matches[1]), slot, true
			}
			continue
		}

		if matches := serverFetchPlanPattern.FindStringSubmatch(host); len(matches) == 4 {
			hasConditional = true
			minPlan, _ := strconv.ParseInt(matches[2], 10, 64)
			maxPlan, _ := strconv.ParseInt(matches[3], 10, 64)
			if user.PlanID >= minPlan && user.PlanID <= maxPlan {
				return strings.TrimSpace(matches[1]), slot, true
			}
			continue
		}

		if matches := serverFetchDayRangePattern.FindStringSubmatch(host); len(matches) == 4 {
			hasConditional = true
			if registrationDays >= 0 {
				minDays, _ := strconv.ParseInt(matches[2], 10, 64)
				maxDays, _ := strconv.ParseInt(matches[3], 10, 64)
				if registrationDays >= minDays && registrationDays <= maxDays {
					return strings.TrimSpace(matches[1]), slot, true
				}
			}
			continue
		}

		if matches := serverFetchDayGTPathern.FindStringSubmatch(host); len(matches) == 3 {
			hasConditional = true
			if registrationDays >= 0 {
				minDays, _ := strconv.ParseInt(matches[2], 10, 64)
				if registrationDays > minDays {
					return strings.TrimSpace(matches[1]), slot, true
				}
			}
			continue
		}

		if matches := serverFetchDayLEPattern.FindStringSubmatch(host); len(matches) == 3 {
			hasConditional = true
			if registrationDays >= 0 {
				maxDays, _ := strconv.ParseInt(matches[2], 10, 64)
				if registrationDays <= maxDays {
					return strings.TrimSpace(matches[1]), slot, true
				}
			}
			continue
		}

		if matches := serverFetchDayShortPattern.FindStringSubmatch(host); len(matches) == 3 {
			hasConditional = true
			if registrationDays >= 0 {
				maxDays, _ := strconv.ParseInt(matches[2], 10, 64)
				if registrationDays <= maxDays {
					return strings.TrimSpace(matches[1]), slot, true
				}
			}
			continue
		}

		if matches := serverFetchUserRangePattern.FindStringSubmatch(host); len(matches) == 4 {
			hasConditional = true
			startID, _ := strconv.ParseInt(matches[2], 10, 64)
			endID, _ := strconv.ParseInt(matches[3], 10, 64)
			if user.ID >= startID && user.ID <= endID {
				return strings.TrimSpace(matches[1]), slot, true
			}
			continue
		}

		defaultHost, fallback = host, slot
	}

	if hasConditional && strings.TrimSpace(defaultHost) == "" {
		return "", -1, false
	}
	defaultHost = strings.TrimSpace(defaultHost)
	if defaultHost == "" {
		return "", -1, false
	}
	return defaultHost, fallback, true
}

func serverFetchUAHit(rawKeywords, ua string) bool {
	ua = strings.TrimSpace(ua)
	hasPositive := false
	positiveMatched := false

	for _, keyword := range strings.Split(rawKeywords, "|") {
		keyword = strings.TrimSpace(keyword)
		keyword = strings.TrimPrefix(strings.TrimPrefix(keyword, "U"), "u")
		if keyword == "" {
			continue
		}
		if normalized, negated := serverFetchNegatedUAKeyword(keyword); negated {
			if ua != "" && strings.Contains(strings.ToLower(ua), strings.ToLower(normalized)) {
				return false
			}
			continue
		}
		if serverFetchMissingUAKeyword(keyword) {
			hasPositive = true
			if strings.TrimSpace(ua) == "" {
				positiveMatched = true
			}
			continue
		}
		hasPositive = true
		if ua != "" && strings.Contains(strings.ToLower(ua), strings.ToLower(keyword)) {
			positiveMatched = true
		}
	}
	if hasPositive {
		return positiveMatched
	}
	return true
}

func serverFetchMissingUAKeyword(keyword string) bool {
	switch strings.ToLower(strings.TrimSpace(keyword)) {
	case "none", "empty", "blank", "null", "missing", "noua", "no-ua", "no_ua":
		return true
	default:
		return false
	}
}

func serverFetchNegatedUAKeyword(keyword string) (string, bool) {
	trimmed := strings.TrimSpace(keyword)
	switch {
	case strings.HasPrefix(trimmed, "!"):
		return strings.TrimSpace(trimmed[1:]), true
	case strings.HasPrefix(trimmed, "-"):
		return strings.TrimSpace(trimmed[1:]), true
	default:
		return "", false
	}
}

func serverGroupAllowed(groupIDs []int64, userGroupID int64) bool {
	return slices.Contains(groupIDs, userGroupID)
}

func serverSortValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case int64:
		return typed, true
	case int32:
		return int64(typed), true
	case int:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case string:
		next, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return next, err == nil
	default:
		return 0, false
	}
}

func serverPortRange(value any) (string, bool) {
	raw := strings.TrimSpace(fmt.Sprint(value))
	if strings.Contains(raw, "-") {
		return raw, true
	}
	return "", false
}

func serverPortInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int32:
		return int64(typed), true
	case int:
		return int64(typed), true
	case float64:
		return int64(typed), typed == float64(int64(typed))
	case string:
		next, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return next, err == nil
	default:
		return 0, false
	}
}

// RandomServicePortBounds exposes only the ranges the subscription renderer
// actually samples. Lists, hopping specs and other protocols remain exact.
func RandomServicePortBounds(kind, raw string) (int64, int64, bool) {
	if strings.Contains(raw, "-") {
		for _, table := range serverFetchTables {
			if table.serverType == kind && table.randomizePort {
				return randomPortBounds(raw)
			}
		}
	}
	return 0, 0, false
}

func randomPortBounds(raw string) (int64, int64, bool) {
	parts := strings.SplitN(raw, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	end, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || start < 1 || start > 65535 || end < 1 || end > 65535 {
		return 0, 0, false
	}
	return min(start, end), max(start, end), true
}

func randomPortInRange(raw string) (int64, bool) {
	start, end, ok := randomPortBounds(raw)
	if !ok {
		return 0, false
	}
	if start == end {
		return start, true
	}
	delta := end - start + 1
	n, err := crand.Int(crand.Reader, big.NewInt(delta))
	if err != nil {
		return start, true
	}
	return start + n.Int64(), true
}

func serverFetchServerKey(timestamp int64, length int) string {
	if timestamp <= 0 || length <= 0 {
		return ""
	}
	sum := md5.Sum([]byte(strconv.FormatInt(timestamp, 10)))
	hexValue := hex.EncodeToString(sum[:])
	if length > len(hexValue) {
		length = len(hexValue)
	}
	return base64.StdEncoding.EncodeToString([]byte(hexValue[:length]))
}

func stripPrivateKey(value any) any {
	settings, ok := value.(map[string]any)
	if !ok {
		return value
	}
	delete(settings, "private_key")
	return settings
}

func decodeServerJSONValue(value any) any {
	raw := strings.TrimSpace(fmt.Sprint(value))
	if raw == "" || strings.EqualFold(raw, "null") {
		return nil
	}

	var object map[string]any
	if err := json.Unmarshal([]byte(raw), &object); err == nil {
		return object
	}

	var list []any
	if err := json.Unmarshal([]byte(raw), &list); err == nil {
		return list
	}

	return value
}

func parseServerStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "null") || raw == "<nil>" {
		return []string{}
	}

	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err == nil {
		return normalizeServerStringList(values)
	}

	var generic []any
	if err := json.Unmarshal([]byte(raw), &generic); err == nil {
		values = make([]string, 0, len(generic))
		for _, item := range generic {
			text := strings.TrimSpace(fmt.Sprint(item))
			if text != "" && text != "<nil>" {
				values = append(values, text)
			}
		}
		return values
	}

	raw = strings.Trim(raw, "[]")
	parts := strings.Split(raw, ",")
	values = make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(strings.Trim(part, `"'`))
		if part != "" && part != "<nil>" {
			values = append(values, part)
		}
	}
	return values
}

func normalizeServerStringList(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func copyStringAnyMap(value map[string]any) map[string]any {
	cloned := make(map[string]any, len(value))
	for key, item := range value {
		cloned[key] = item
	}
	return cloned
}
