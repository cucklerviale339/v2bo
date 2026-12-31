package user

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/platform/addrutil"
	"forest/go-api/internal/platform/userselector"
	"forest/go-api/internal/subscribelink"
)

type routeReadMode uint8

const (
	routeReport routeReadMode = iota
	routeRequest
	routeLegacy
	routeRequestUnderlying
)

// Real requests pass the actual UA (including the empty string). Only an
// estimate with ua=nil uses a previous sample. A nil ID slice means all users.
func RouteDecisions(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeReport, false)
}

// RequestRouteDecisions uses exactly the existing Servers availability
// criteria. Downloading a profile never changes node authentication.
func RequestRouteDecisions(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeRequest, false)
}

// RouteDownloadableSQL matches knowledgeUserAvailable for profiles. The query
// must alias v2_user as u and pass the decision time in Unix seconds as $1.
func RouteDownloadableSQL() string {
	return `u.banned=0 AND u.transfer_enable>0 AND (u.expired_at IS NULL OR u.expired_at<=0 OR u.expired_at>$1)`
}

func RequestRouteDecisionsWithoutInsider(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeRequest, true)
}

// RequestRouteDecisionsWithoutOverrides exposes the original business
// membership or node default, ignoring both global layers. Keep the same
// download eligibility, node permissions and independent restrictions.
func RequestRouteDecisionsWithoutOverrides(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeRequestUnderlying, true)
}

// RouteDecisionsWithoutInsider retains feedback memberships, ignoring only
// insider rules (including independent exclusions carried by those rules).
func RouteDecisionsWithoutInsider(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeReport, true)
}

// LegacyRouteDecisions is deliberately explicit. Never use it as a fallback
// on a failed read of assignments or global rules.
func LegacyRouteDecisions(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeLegacy, false)
}

// LegacyRouteDecisionsWithoutInsider is the legacy side of the migration
// audit for underlying routes, including old local rules and restrictions.
func LegacyRouteDecisionsWithoutInsider(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string) ([]RouteDecision, error) {
	return compareRoutes(ctx, q, at, ids, ua, routeLegacy, true)
}

func compareRoutes(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string, mode routeReadMode, withoutInsider bool) ([]RouteDecision, error) {
	if ids != nil && len(ids) == 0 {
		return []RouteDecision{}, nil
	}
	var d *routeDataset
	err := withRouteRead(ctx, q, func(q DispatchQueryer) error {
		var err error
		d, err = loadRouteDataset(ctx, q, at, ids, ua, mode, withoutInsider)
		return err
	})
	if err != nil {
		return nil, err
	}
	return d.decisions(ctx)
}

func loadRouteDataset(ctx context.Context, q DispatchQueryer, at int64, ids []int64, ua *string, mode routeReadMode, withoutInsider bool) (*routeDataset, error) {
	nodes, err := routeNodeList(ctx, q)
	if err != nil {
		return nil, err
	}
	d := &routeDataset{now: at, nodes: nodes}
	if mode != routeLegacy {
		_, d.versions, err = readRoutingVersions(ctx, q)
		if err != nil {
			return nil, err
		}
	}
	if err = d.load(ctx, q, ids, ua, mode, withoutInsider); err != nil {
		return nil, err
	}
	return d, nil
}

func routeTime() int64 {
	if os.Getenv("FOREST_TEST_ADDRESS_PREVIEW") == "1" {
		if n, err := strconv.ParseInt(os.Getenv("FOREST_ADDRESS_SNAPSHOT"), 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return time.Now().Unix()
}

func readRoutingVersions(ctx context.Context, q DispatchQueryer) (bool, routeVersions, error) {
	rows, err := q.QueryContext(ctx, `SELECT enabled,epoch,insider_version,node_version FROM v2_entry_routing WHERE id=1`)
	if err != nil {
		return false, routeVersions{}, fmt.Errorf("读取下发版本: %w", err)
	}
	defer rows.Close()
	var v routeVersions
	var enabled bool
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return false, v, err
		}
		return false, v, errors.New("站点下发版本缺失")
	}
	if err = rows.Scan(&enabled, &v.epoch, &v.insider, &v.node); err != nil {
		return false, v, err
	}
	return enabled, v, rows.Err()
}

// The reporting path fetches only information needed for decisions. Full
// subscription rows are loaded separately and only when rendering a request.
func routeNodeList(ctx context.Context, q DispatchQueryer) ([]routeNode, error) {
	query := make([]string, 0, len(serverFetchTables))
	for _, table := range serverFetchTables {
		independent := "false"
		if table.serverType == "v2node" {
			independent = "independent_entry"
		}
		query = append(query, `SELECT '`+table.serverType+`' AS kind,id,COALESCE(name,''),COALESCE(host,''),COALESCE(group_id::text,''),COALESCE(port::text,''),`+independent+` FROM `+table.table+` WHERE "show"=1`)
	}
	rows, err := q.QueryContext(ctx, strings.Join(query, " UNION ALL ")+` ORDER BY 1,2`)
	if err != nil {
		return nil, fmt.Errorf("查询可见节点: %w", err)
	}
	defer rows.Close()
	var nodes []routeNode
	for rows.Next() {
		var n routeNode
		var permissions, port string
		if err := rows.Scan(&n.kind, &n.id, &n.name, &n.host, &permissions, &port, &n.independent); err != nil {
			return nil, err
		}
		n.key = nodeAddressServerKey(n.kind, n.id)
		n.host = strings.TrimSpace(n.host)
		n.port = routePort(port)
		if n.port == 0 {
			continue
		}
		n.permissions = parseIDString(permissions)
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

func (d *routeDataset) load(ctx context.Context, q DispatchQueryer, ids []int64, ua *string, mode routeReadMode, withoutInsider bool) error {
	var err error
	if d.accounts == nil {
		d.accounts, err = readRouteAccounts(ctx, q, d.nodes, d.now, ids, ua, mode)
		if err != nil {
			return err
		}
	}
	if len(d.accounts) == 0 {
		return nil
	}
	d.insiders, err = readInsiderSelector(ctx, q, mode != routeLegacy)
	if err != nil {
		return err
	}
	rules := make([]nodeAddressRule, 0, len(d.insiders.rules))
	for _, r := range d.insiders.rules {
		if mode != routeLegacy {
			if _, err := userselector.Compile(r.MatchUserIDs, r.MatchUserIDRanges); err != nil || len(r.MatchUserIDs)+len(r.MatchUserIDRanges) == 0 {
				return fmt.Errorf("全局规则 #%d 的用户范围无效", r.ID)
			}
			if (r.Host != "" && !addrutil.IsIPOrHostname(NormalizeDispatchHost(r.Host))) || (r.Host == "" && len(r.ExtraNodes) == 0) {
				return fmt.Errorf("全局规则 #%d 的下发内容无效", r.ID)
			}
		}
		rules = append(rules, r.nodeAddressRule)
	}
	d.insiders.index = indexDispatchRules(rules)
	if withoutInsider {
		d.insiders = nil
	}
	if mode == routeLegacy {
		return d.loadLegacy(ctx, q, ids)
	}
	if err := d.readBindings(ctx, q); err != nil {
		return err
	}
	needMembers := false
	for _, a := range d.accounts {
		r, hit := d.insiders.Resolve(a.ID)
		replacement := len(r.ExtraNodes) > 0 && r.ExtraNodesPosition == subscribelink.PositionReplace
		if !hit || (r.Host == "" && !replacement) {
			needMembers = true
			break
		}
	}
	if !needMembers {
		return nil
	}
	return d.readMembers(ctx, q, ids, mode != routeRequestUnderlying)
}

func readRouteAccounts(ctx context.Context, q DispatchQueryer, nodes []routeNode, at int64, ids []int64, ua *string, mode routeReadMode) ([]routeAccount, error) {
	client := "NULL::text"
	samples := ""
	if ua == nil {
		for _, n := range nodes {
			if strings.Contains(n.host, "(U") {
				// Compare the same pre-cutover window on both sides of a
				// migration. Access logs after the switch include metadata,
				// errors and HEAD, and can never stand in for a delivered body.
				found, err := routeAccessLogExists(ctx, q)
				if err != nil {
					return nil, err
				}
				legacy := "NULL::text"
				if found {
					legacy = `(SELECT l.user_agent FROM v2_subscribe_access_log l
 WHERE l.user_id=u.id AND l.accessed_at >= GREATEST(COALESCE(u.created_at,0),$1::bigint-7776000)
  AND NOT EXISTS(SELECT FROM v2_entry_retired_account d WHERE d.user_id=u.id AND d.retired_at>=l.accessed_at)
  AND l.accessed_at<=$1 AND l.accessed_at < CASE WHEN rt.enabled THEN rt.switched_at ELSE $1::bigint END
 ORDER BY l.accessed_at DESC,l.id DESC LIMIT 1)`
				}
				samples = ` JOIN v2_entry_routing rt ON rt.id=1
 LEFT JOIN v2_entry_client_sample cs ON rt.enabled AND cs.user_id=u.id AND cs.epoch=rt.epoch
  AND cs.delivered_at BETWEEN GREATEST(rt.switched_at,COALESCE(u.created_at,0),$1::bigint-7776000) AND $1`
				// A successful but unusable UA (NULL) must override stale
				// history. An actual empty UA ('') is known, not missing.
				client = `CASE WHEN cs.user_id IS NOT NULL THEN cs.user_agent ELSE ` + legacy + ` END`
				break
			}
		}
	}
	// Report and automatic actions require valid subscribers. The previous
	// profile endpoint checks knowledgeUserAvailable after normalizeNullableExpiry.
	// Keep the same boundaries on both sides of a migration comparison.
	where := validSubscriberSQL
	restriction := `EXISTS(SELECT 1 FROM v2_entry_restriction x WHERE x.user_id=u.id AND x.released_at=0)`
	if mode == routeRequest || mode == routeLegacy || mode == routeRequestUnderlying {
		where = RouteDownloadableSQL()
	}
	if mode == routeLegacy {
		restriction = "false"
	}
	args := []any{at}
	if ids != nil {
		where += ` AND u.id=ANY($2::bigint[])`
		args = append(args, ids)
	}
	rows, err := q.QueryContext(ctx, `SELECT u.id,COALESCE(u.group_id,0),COALESCE(u.plan_id,0),COALESCE(u.created_at,0),`+client+`,`+restriction+` FROM v2_user u`+samples+` WHERE `+where+` ORDER BY u.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询订阅权限: %w", err)
	}
	defer rows.Close()
	accounts := []routeAccount{}
	for rows.Next() {
		var a routeAccount
		var sample sql.NullString
		if err := rows.Scan(&a.ID, &a.GroupID, &a.PlanID, &a.CreatedAt, &sample, &a.restricted); err != nil {
			return nil, err
		}
		if ua != nil {
			a.ua, a.uaKnown = *ua, true
		} else {
			a.ua, a.uaKnown = sample.String, sample.Valid
		}
		accounts = append(accounts, a)
	}
	return accounts, rows.Err()
}

func routeAccessLogExists(ctx context.Context, q DispatchQueryer) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT to_regclass('v2_subscribe_access_log') IS NOT NULL`)
	if err != nil {
		return false, fmt.Errorf("查询客户端历史记录: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return false, err
		}
		return false, sql.ErrNoRows
	}
	var found bool
	if err := rows.Scan(&found); err != nil {
		return false, err
	}
	return found, rows.Err()
}

func (d *routeDataset) readBindings(ctx context.Context, q DispatchQueryer) error {
	rows, err := q.QueryContext(ctx, `SELECT b.server_type,b.server_id,b.address_group_id,b.version,g.enabled FROM v2_node_address_binding b LEFT JOIN v2_node_address_group g ON g.id=b.address_group_id`)
	if err != nil {
		return fmt.Errorf("查询节点绑定: %w", err)
	}
	defer rows.Close()
	byKey := make(map[string]*routeNode, len(d.nodes))
	for i := range d.nodes {
		byKey[d.nodes[i].key] = &d.nodes[i]
	}
	for rows.Next() {
		var kind string
		var id, address, version int64
		var enabled sql.NullInt64
		if err := rows.Scan(&kind, &id, &address, &version, &enabled); err != nil {
			return err
		}
		n := byKey[nodeAddressServerKey(kind, id)]
		if n == nil || n.independent {
			continue
		}
		if !enabled.Valid || n.address != 0 || address <= 0 {
			n.brokenBinding = true
		} else if enabled.Int64 == 1 {
			n.address, n.binding = address, version
		}
	}
	return rows.Err()
}

// The zero scope belongs to a manual feedback group. Never write it into a
// node's binding or replace the user's actual scoped membership with it.
const feedbackScope int64 = 0

// This mirrors the database constraint on feedback memberships. If the
// referenced group is invalid, keep the membership with a missing target so
// an affected request fails instead of silently exposing a lower address.
const feedbackTargetSQL = `g.active AND g.address_id=0 AND g.route_scope='global'
 AND g.lifecycle_role='ordinary' AND g.kind<>'confirmed' AND g.manual_only AND g.roster_frozen
 AND g.policy='fixed' AND g.host<>'' AND g.temporary_host='' AND g.ordinary_host=''`

func (d *routeDataset) readMembers(ctx context.Context, q DispatchQueryer, ids []int64, withFeedback bool) error {
	query := `SELECT a.user_id,a.address_id,COALESCE(a.group_id,0),a.version,
COALESCE(g.generation,0),COALESCE(NULLIF(g.temporary_host,''),g.host,''),a.default_hosts
FROM v2_entry_assignment a LEFT JOIN v2_dispatch_investigation_group g
 ON g.address_id=a.address_id AND g.id=a.group_id AND g.active AND g.route_scope='business'
WHERE a.address_id>0`
	var args []any
	if ids != nil {
		query += ` AND a.user_id=ANY($1::bigint[])`
		args = append(args, ids)
	}
	if withFeedback {
		query += `
UNION ALL
SELECT f.user_id,0,f.group_id,f.version,COALESCE(g.generation,0),COALESCE(g.host,''),''
FROM v2_entry_feedback_member f LEFT JOIN v2_dispatch_investigation_group g
 ON g.id=f.group_id AND ` + feedbackTargetSQL
		if ids != nil {
			query += ` WHERE f.user_id=ANY($1::bigint[])`
		}
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("查询成员分配: %w", err)
	}
	defer rows.Close()
	d.members = map[routeMemberKey]routeMember{}
	for rows.Next() {
		var k routeMemberKey
		var m routeMember
		if err := rows.Scan(&k.account, &k.address, &m.group, &m.version, &m.generation, &m.host, &m.defaults); err != nil {
			return err
		}
		if _, seen := d.members[k]; seen {
			return fmt.Errorf("地址组 #%d 存在重复归属", k.address)
		}
		d.members[k] = m
	}
	return rows.Err()
}

func (d *routeDataset) loadLegacy(ctx context.Context, q DispatchQueryer, ids []int64) error {
	old, err := loadNodeAddressSelectorFrom(ctx, q)
	if err != nil {
		return err
	}
	old.indexes = map[int64]dispatchRuleIndex{}
	for group, rules := range old.rules {
		old.indexes[group] = indexDispatchRules(rules)
	}
	d.oldAddresses = old
	for i := range d.nodes {
		if !d.nodes[i].independent {
			d.nodes[i].address = old.bindings[d.nodes[i].key]
		}
	}
	var uid int64
	if len(ids) == 1 {
		uid = ids[0]
	}
	confirmed, err := loadConfirmedInvestigationMembers(ctx, q, uid)
	if err != nil {
		return err
	}
	restricted := make(map[int64]bool, len(confirmed))
	for _, id := range confirmed {
		restricted[id] = true
	}
	for i, a := range d.accounts {
		d.accounts[i].restricted = restricted[a.ID]
	}
	// Batch previews (including feedback migration) need every competing
	// assignment of the requested accounts, not the site's entire roster.
	// Keep the single-user equality plan and the nil full-site snapshot.
	assignments, err := queryInvestigationAssignments(ctx, q, uid, nil, 0, false, ids)
	if err != nil {
		return err
	}
	d.oldAssignments = map[int64][]InvestigationAssignment{}
	for _, m := range assignments {
		d.oldAssignments[m.UserID] = append(d.oldAssignments[m.UserID], m)
	}
	return nil
}
