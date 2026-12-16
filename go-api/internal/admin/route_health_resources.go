package admin

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"forest/go-api/internal/subscribelink"
)

// A resource can have many kinds of owners, even if no subscriber currently
// qualifies. Keep observed IP aliases separate from hostnames: aliases prevent
// unsafe reuse but never supply a port check or a member attribution.
type routeResource struct {
	// Positive owners are groups; negative owners are global rules. Zero means
	// an independent resource such as a node default or a cooling reservation.
	Owner   int64
	Node    string
	Name    string
	Alias   string
	Cooling bool
}

type routeResources map[string][]routeResource

func (a routeResources) add(host string, owner routeResource) {
	host = routeHealthHost(host)
	if host == "" {
		return
	}
	for _, v := range a[host] {
		if v == owner {
			return
		}
	}
	a[host] = append(a[host], owner)
}

func (a routeResources) occupied(host string, exceptOwner int64) (bool, bool) {
	var shared, cooling bool
	for _, v := range a[routeHealthHost(host)] {
		if v.Cooling {
			cooling = true
			continue
		}
		if exceptOwner == 0 || v.Owner != exceptOwner {
			shared = true
		}
	}
	return shared, cooling
}

func (a routeResources) descriptions() map[string][]string {
	refs := map[string][]string{}
	for host, owners := range a {
		seen := map[string]bool{}
		for _, x := range owners {
			if !seen[x.Name] {
				refs[host] = append(refs[host], x.Name)
				seen[x.Name] = true
			}
		}
		sort.Strings(refs[host])
	}
	return refs
}

type routeAlias struct{ host, ip string }

// A name can be occupied because another name points to the same backend.
// Preserve the actual owner in both directions so the group's own address
// does not count as a second independent owner when evaluating an incident.
func (a routeResources) reserveAliases(aliases []routeAlias) {
	for _, x := range aliases {
		for _, owner := range a[x.host] {
			a.add(x.ip, routeResource{Owner: owner.Owner, Name: "监控解析 " + x.host, Alias: x.host, Cooling: owner.Cooling})
		}
	}
	for _, x := range aliases {
		for _, owner := range a[x.ip] {
			if owner.Alias == x.host {
				continue
			}
			a.add(x.host, routeResource{Owner: owner.Owner, Name: "共用解析 " + x.ip, Cooling: owner.Cooling})
		}
	}
}

// One source for reservations and the administrative lookup. A disabled
// explicit address remains reserved, while only active extra nodes count.
// The caller only sees an address, a port and a rule identifier, never a URL.
func visitGlobalReferences(ctx context.Context, q dispatchQueryer, visit func(routeSourceKey, int64)) error {
	return scanRouteRows(ctx, q, `SELECT id,host,CASE WHEN enabled=1 THEN extra_nodes ELSE '' END
 FROM v2_insider_rule WHERE host<>'' OR (enabled=1 AND extra_nodes NOT IN ('','[]','null')) ORDER BY id`, func(row *sql.Rows) error {
		var id int64
		var host, raw string
		if err := row.Scan(&id, &host, &raw); err != nil {
			return err
		}
		if host = normRouteHost(host); host != "" {
			visit(routeSourceKey{host: host, source: "insider", rule: id}, 0)
		}
		if raw == "" || raw == "[]" || raw == "null" {
			return nil
		}
		links, err := subscribelink.DecodeList(raw)
		if err != nil {
			return fmt.Errorf("无法核实全局规则 #%d 的附加地址", id)
		}
		for _, link := range links {
			x, err := subscribelink.Parse(link)
			if err != nil {
				return fmt.Errorf("无法核实全局规则 #%d 的附加地址", id)
			}
			host := normRouteHost(fmt.Sprint(x["host"]))
			port, err := strconv.ParseInt(fmt.Sprint(x["port"]), 10, 64)
			if host == "" || err != nil || port <= 0 || port > 65535 {
				return fmt.Errorf("无法核实全局规则 #%d 的附加地址", id)
			}
			visit(routeSourceKey{host: host, source: "extra", rule: id}, port)
		}
		return nil
	})
}

func collectGlobalReferences(ctx context.Context, tx *sql.Tx, add func(routeSourceKey) *routeCount) error {
	return visitGlobalReferences(ctx, tx, func(k routeSourceKey, port int64) {
		ref := add(k)
		ref.configured = true
		if port > 0 {
			if ref.ports == nil {
				ref.ports = map[int64]bool{}
			}
			ref.ports[port] = true
		}
	})
}

// This query deliberately never references the retired tables, not even under
// a false predicate. Users who cannot currently receive an address can still
// regain access through an existing assignment or rule.
func scopedRouteResources(ctx context.Context, q dispatchQueryer, at int64) (routeResources, error) {
	return routeResourceInventory(ctx, q, at, nil)
}

// Validation runs after the edited node rows were written to the transaction.
// Supply the pre-edit defaults in that case, so a newly saved node cannot
// claim its own destination or hide a recent delivery reservation.
func routeResourceInventory(ctx context.Context, q dispatchQueryer, at int64, previousNodes map[string]*RouteNode) (routeResources, error) {
	refs := routeResources{}
	statements := []string{
		`SELECT host,id AS group_id,'谁是卧底 #'||id AS label,false AS cooling
    FROM v2_dispatch_investigation_group g WHERE active AND (address_id>0 OR ` + routeFeedbackSQL + `) AND host<>''`,
		`SELECT temporary_host,id,'临时入口 #'||id,false FROM v2_dispatch_investigation_group
    WHERE active AND address_id>0 AND temporary_host<>''`,
		`SELECT host,group_id,'维护保留 #'||group_id,false FROM v2_entry_maintenance WHERE host<>''`,
		`SELECT host,0,'释放冷却中',true FROM v2_entry_cooldown WHERE until_at>$1`,
	}
	if previousNodes == nil {
		for _, kind := range sortedRouteKeys(managedServerDefinitions) {
			// Protocol and table names come from the application's static registry.
			statements = append(statements, `SELECT host,0,'节点管理 `+kind+` #'||id,false FROM `+quoteIdentifier(managedServerDefinitions[kind].table)+` WHERE host<>''`)
		}
	} else {
		for key, n := range previousNodes {
			for host := range routeDefaultBranches(n.Host) {
				refs.add(host, routeResource{Node: key, Name: "节点管理 " + key})
			}
		}
	}
	err := scanRouteRows(ctx, q, strings.Join(statements, " UNION ALL "), func(row *sql.Rows) error {
		var host string
		var owner routeResource
		if e := row.Scan(&host, &owner.Owner, &owner.Name, &owner.Cooling); e != nil {
			return e
		}
		for _, part := range strings.Split(host, ",") {
			base, _, _ := strings.Cut(part, "(")
			refs.add(base, owner)
		}
		return nil
	}, at)
	if err != nil {
		return nil, err
	}
	err = visitGlobalReferences(ctx, q, func(k routeSourceKey, _ int64) {
		name := fmt.Sprintf("内鬼管理规则 #%d", k.rule)
		if k.source == "extra" {
			name = fmt.Sprintf("全局规则 #%d 附加节点", k.rule)
		}
		refs.add(k.host, routeResource{Owner: -k.rule, Name: name})
	})
	if err != nil {
		return nil, err
	}
	// A recent receipt is a short-lived reservation even after its reference is
	// removed, including delayed responses that raced an earlier switch.
	err = scanRouteRows(ctx, q, `SELECT t.host FROM (SELECT DISTINCT host FROM v2_dispatch_check_target WHERE kind='pool') t
   WHERE EXISTS(SELECT FROM v2_entry_receipt r WHERE r.host=t.host AND r.delivered_at BETWEEN $1 AND $2)`, func(row *sql.Rows) error {
		var host string
		if e := row.Scan(&host); e != nil {
			return e
		}
		if len(refs[routeHealthHost(host)]) == 0 {
			refs.add(host, routeResource{Name: "最近 30 分钟仍有下发", Cooling: true})
		}
		return nil
	}, at-1800, at)
	if err != nil {
		return nil, err
	}
	// Losing a DNS answer during an outage must not free that address for the
	// very same outage. Only consult history for a missing current answer on
	// this exact target, probe, configuration and session.
	var aliases []routeAlias
	err = scanRouteRows(ctx, q, `WITH readings AS (
   SELECT m.id AS monitor_id,m.id AS target_id,m.version,m.host,s.probe_id,s.resolved_ip FROM v2_dispatch_monitor m
   JOIN v2_dispatch_monitor_state s ON s.monitor_id=m.id AND s.version=m.version
   WHERE m.enabled AND NOT m.deleted
   UNION ALL SELECT m.id,s.target_id,m.version,m.host,s.probe_id,s.resolved_ip FROM v2_dispatch_monitor m
   JOIN v2_dispatch_monitor_port_state s ON s.monitor_id=m.id AND s.version=m.version
   WHERE m.enabled AND NOT m.deleted
  ) SELECT DISTINCT s.host,COALESCE(NULLIF(s.resolved_ip,''),(
    SELECT h.payload->>'resolved_ip' FROM v2_dispatch_history h
     WHERE h.source='entry' AND h.target_id=s.target_id AND h.probe_id=s.probe_id AND h.kind='sample'
       AND h.version=s.version AND h.run_id=b.run_id AND h.created_at BETWEEN $1 AND $2
       AND h.success AND h.payload->>'resolved_ip'<>''
     ORDER BY h.created_at DESC,h.id DESC LIMIT 1),'')
  FROM readings s JOIN v2_dispatch_monitor_probe b ON b.monitor_id=s.monitor_id AND b.probe_id=s.probe_id`, func(row *sql.Rows) error {
		var name, ip string
		if e := row.Scan(&name, &ip); e != nil {
			return e
		}
		name = routeHealthHost(name)
		ip = autoResolvedIP("", ip)
		if autoResolvedIP("", name) != "" || ip == "" || name == "" {
			return nil
		}
		aliases = append(aliases, routeAlias{name, ip})
		return nil
	}, at-86400, at)
	if err == nil {
		refs.reserveAliases(aliases)
	}
	return refs, err
}
