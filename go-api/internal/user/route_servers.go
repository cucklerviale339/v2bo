package user

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"forest/go-api/internal/platform/postgres"
	"forest/go-api/internal/subscribelink"
)

// Keep selector and database detail available through errors.Unwrap for
// internal diagnostics only. Public subscription handlers return err.Error().
type subscriptionRouteError struct{ cause error }

func (e subscriptionRouteError) Error() string { return "暂时无法生成订阅，请稍后重试" }
func (e subscriptionRouteError) Unwrap() error { return e.cause }

// A successful request takes exactly one snapshot of the routing mode,
// eligibility, visible server definitions, global rules and assignments.
// Rendering, external lookups and delivery writes never hold this transaction.
func (s *DBService) Servers(ctx context.Context, userID int64, ua string) (result []map[string]any, err error) {
	trace, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if trace != nil {
		trace.reset(s, userID)
	}
	if s == nil || s.db == nil {
		return nil, ErrUnavailable
	}
	defer func() {
		if err != nil {
			if trace != nil {
				trace.reset(nil, 0)
			}
			err = subscriptionRouteError{cause: err}
		}
	}()
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return nil, err
	}
	if trace != nil && trace.forest {
		if err := s.ensureClientEntrySchema(ctx); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Capture the decision clock before the transaction's first snapshot.
	selectedAt := routeTime()
	active, versions, err := readRoutingVersions(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !active {
		// A member transfer replaces rule ranges and inserts links in the
		// same transaction. Never read one side from a newer snapshot.
		old, err := s.legacyServers(ctx, tx, userID, ua, selectedAt)
		if err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		// Refuse a response straddling the one-way migration boundary.
		recheck, err := postgres.RoutingActive(ctx, s.db)
		if err != nil {
			return nil, err
		}
		if recheck {
			return nil, errors.New("站点下发版本已经更新，请重新请求订阅")
		}
		return old, nil
	}
	d := &routeDataset{now: selectedAt, versions: versions}
	// The request carries an explicit UA. Reject unavailable subscriptions
	// before reading any managed server definitions or extra links.
	account := routeAccount{ua: ua, uaKnown: true}
	account.serverFetchUser, err = loadServerFetchUserFrom(ctx, tx, userID, &account.restricted)
	if err != nil {
		return nil, err
	}
	if !knowledgeUserAvailable(account.Banned, account.TransferEnable, account.ExpiredAt, d.now) {
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return s.renderDecisions(ctx, d, nil, nil, nil)
	}
	d.accounts = []routeAccount{account}
	if trace != nil {
		trace.client = &routeClientHint{ua: routeSampleUA(ua), created: account.CreatedAt, epoch: versions.epoch}
	}
	raw, err := d.loadServerRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err = d.load(ctx, tx, []int64{userID}, &ua, routeRequest, false); err != nil {
		return nil, err
	}
	decisions, err := d.decisions(ctx)
	if err != nil {
		return nil, err
	}
	checks, err := raw.checks(ctx, tx, decisions, d.now)
	if err != nil {
		return nil, err
	}
	if trace != nil && trace.forest {
		trace.groups, err = routeClientGroups(ctx, tx)
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s.renderDecisions(ctx, d, raw, checks, decisions)
}

type routeServerRow struct {
	table serverFetchTable
	row   map[string]any
	byID  map[int64]map[string]any
}
type routeServerRows map[string]routeServerRow

func (d *routeDataset) loadServerRows(ctx context.Context, q DispatchQueryer) (routeServerRows, error) {
	raw := routeServerRows{}
	for _, t := range serverFetchTables {
		rows, err := queryRowsAsMapsFrom(ctx, q, `SELECT * FROM `+t.table+` WHERE "show"=1 ORDER BY sort NULLS LAST,id`)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 节点: %w", t.serverType, err)
		}
		byID := make(map[int64]map[string]any, len(rows))
		for _, row := range rows {
			id := mapInt64(row["id"])
			key := nodeAddressServerKey(t.serverType, id)
			byID[id] = row
			raw[key] = routeServerRow{t, row, byID}
			n := routeNode{key: key, id: id, kind: t.serverType, port: routePort(row["port"]),
				independent: independentV2Node(t.serverType, row), permissions: parseIDString(fmt.Sprint(row["group_id"]))}
			if n.port == 0 {
				continue
			}
			if row["name"] != nil {
				n.name = fmt.Sprint(row["name"])
			}
			if row["host"] != nil {
				n.host = strings.TrimSpace(fmt.Sprint(row["host"]))
			}
			d.nodes = append(d.nodes, n)
		}
	}
	return raw, nil
}

func (raw routeServerRows) checks(ctx context.Context, q DispatchQueryer, decisions []RouteDecision, at int64) (map[string]int64, error) {
	keys := make([]string, 0, len(decisions))
	for _, r := range decisions {
		if r.Source == "extra" {
			continue
		}
		n, ok := raw[r.Node]
		if !ok {
			return nil, errors.New("节点定义与下发决定不一致")
		}
		id := mapInt64(n.row["parent_id"])
		if id <= 0 {
			id = mapInt64(n.row["id"])
		}
		keys = append(keys, n.table.lastCheckKeyPrefix+strconv.FormatInt(id, 10))
	}
	return loadServerChecks(ctx, q, keys, at)
}

func loadServerChecks(ctx context.Context, q DispatchQueryer, keys []string, at int64) (map[string]int64, error) {
	out := map[string]int64{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT k,v FROM v2_runtime_kv WHERE k=ANY($1::text[]) AND (expire_at<=0 OR expire_at>$2)`, keys, at)
	if err != nil {
		return nil, fmt.Errorf("查询节点在线状态: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key], _ = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	}
	return out, rows.Err()
}

func (s *DBService) renderDecisions(ctx context.Context, d *routeDataset, raw routeServerRows, checks map[string]int64, decisions []RouteDecision) ([]map[string]any, error) {
	trace, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if trace != nil {
		trace.routes = map[string]RouteDecision{}
		trace.replacement = false
		trace.selectedAt = d.now
	}
	servers := make([]map[string]any, 0, len(decisions))
	var extras []RouteDecision
	for _, r := range decisions {
		if r.Unknown {
			return nil, errors.New("实时下发缺少必要的客户端信息")
		}
		if r.Source == "extra" {
			extras = append(extras, r)
			continue
		}
		n, ok := raw[r.Node]
		if !ok {
			return nil, errors.New("节点定义已失效")
		}
		item, err := s.normalizeServerWithChecks(ctx, n.table, n.row, n.byID, checks)
		if err != nil {
			return nil, err
		}
		delete(item, "independent_entry")
		switch r.Source {
		case "group", "feedback":
			item["host"] = InvestigationHost{Value: r.Host, GroupID: r.Group, Generation: r.Generation, Node: r.Node, AddressID: r.Address, RelationVersion: r.RelationVersion}
		case "insider":
			item["host"] = AddressGroupHost(r.Host)
		case "default":
			item["host"] = r.Host
		default:
			return nil, errors.New("节点下发来源无法识别")
		}
		r.Port = NormalizeRoutePort(item)
		if r.Port == 0 {
			return nil, errors.New("节点下发端口无效")
		}
		item["is_online"] = int64(0)
		if d.now-300 <= mapInt64(item["last_check_at"]) {
			item["is_online"] = int64(1)
		}
		if trace != nil {
			trace.routes[r.Node] = r
		}
		servers = append(servers, item)
	}
	sort.SliceStable(servers, func(i, j int) bool {
		left, okLeft := serverSortValue(servers[i]["sort"])
		right, okRight := serverSortValue(servers[j]["sort"])
		if okLeft != okRight {
			return okLeft
		}
		if okLeft && left != right {
			return left < right
		}
		return mapInt64(servers[i]["id"]) < mapInt64(servers[j]["id"])
	})
	if len(extras) > 0 {
		rule, ok := d.insiders.Resolve(extras[0].User)
		if !ok || rule.ID != extras[0].Rule {
			return nil, errors.New("全局替换规则已失效")
		}
		servers = appendNodeAddressExtraNodes(servers, []nodeAddressRule{rule})
		i := 0
		for _, x := range servers {
			if !subscribelink.IsExtra(x) {
				continue
			}
			if i >= len(extras) {
				return nil, errors.New("额外节点不一致")
			}
			delete(x, "node_address_rule_id")
			if trace != nil {
				trace.replacement = extras[i].Replacement
				trace.routes[traceServerKey(x)] = extras[i]
			}
			i++
		}
		if i != len(extras) {
			return nil, errors.New("额外节点内容不完整")
		}
	}
	for _, item := range servers {
		// Include changed ports and protocol attributes, not merely the host
		// and a second-resolution timestamp. Private ownership is never hashed
		// or exposed. Equal output may correctly produce a 304 after a move.
		delete(item, "cache_key")
		b, err := json.Marshal(item)
		if err != nil {
			return nil, fmt.Errorf("生成订阅内容版本: %w", err)
		}
		sum := sha256.Sum256(b)
		item["cache_key"] = hex.EncodeToString(sum[:])
	}
	return servers, nil
}

func traceServerKey(item map[string]any) string {
	return nodeAddressServerKey(fmt.Sprint(item["type"]), mapInt64(item["id"]))
}

// RouteTraceOf reads the identity carried only in this request. Never derive
// ownership from a candidate host after the client adapter has rendered it.
func RouteTraceOf(ctx context.Context, item map[string]any) (RouteDecision, bool) {
	trace, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if trace == nil {
		return RouteDecision{}, false
	}
	r, ok := trace.routes[traceServerKey(item)]
	if !ok || trace.account > 0 && r.User != trace.account || NormalizeDispatchHost(fmt.Sprint(item["host"])) != r.Host || routePort(item["port"]) != r.Port {
		return RouteDecision{}, false
	}
	return r, ok
}

func ScopedRouteTrace(ctx context.Context) (active, replacement bool) {
	trace, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if trace == nil {
		return false, false
	}
	return trace.routes != nil, trace.replacement
}
