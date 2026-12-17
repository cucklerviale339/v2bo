package admin

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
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
// Only expose the parsed address and rule identifier, never a URL.
func visitGlobalReferences(ctx context.Context, q dispatchQueryer, visit func(routeSourceKey)) error {
	return scanRouteRows(ctx, q, `SELECT id,host,CASE WHEN enabled=1 THEN extra_nodes ELSE '' END
 FROM v2_insider_rule WHERE host<>'' OR (enabled=1 AND extra_nodes NOT IN ('','[]','null')) ORDER BY id`, func(row *sql.Rows) error {
		var id int64
		var host, raw string
		if err := row.Scan(&id, &host, &raw); err != nil {
			return err
		}
		if host = normRouteHost(host); host != "" {
			visit(routeSourceKey{host: host, source: "insider", rule: id})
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
			visit(routeSourceKey{host: host, source: "extra", rule: id})
		}
		return nil
	})
}

func collectGlobalReferences(ctx context.Context, tx *sql.Tx, add func(routeSourceKey) *routeCount) error {
	return visitGlobalReferences(ctx, tx, func(k routeSourceKey) {
		add(k).configured = true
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
// claim its own destination.
func routeResourceInventory(ctx context.Context, q dispatchQueryer, at int64, previousNodes map[string]*RouteNode) (routeResources, error) {
	refs := routeResources{}
	statements := []string{
		`SELECT host,id AS group_id,'谁是卧底 #'||id AS label,false AS cooling
    FROM v2_dispatch_investigation_group g WHERE active AND (address_id>0 OR ` + routeFeedbackSQL + `) AND host<>''`,
		`SELECT temporary_host,id,'临时入口 #'||id,false FROM v2_dispatch_investigation_group
    WHERE active AND address_id>0 AND temporary_host<>''`,
		`SELECT host,group_id,'维护保留 #'||group_id,false FROM v2_entry_maintenance WHERE host<>''`,
		`SELECT host,group_id,'故障恢复保留 #'||event_id,false FROM v2_entry_incident WHERE closed_at=0 AND marked_at>0`,
		`SELECT m.host,g.id,'分组监控 #'||g.id,false FROM v2_dispatch_investigation_group g
    JOIN v2_dispatch_monitor m ON m.id IN(g.monitor_id,g.temporary_monitor_id)
    WHERE g.active AND m.host NOT IN(g.host,g.temporary_host)`,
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
	err = visitGlobalReferences(ctx, q, func(k routeSourceKey) {
		name := fmt.Sprintf("内鬼管理规则 #%d", k.rule)
		if k.source == "extra" {
			name = fmt.Sprintf("全局规则 #%d 附加节点", k.rule)
		}
		refs.add(k.host, routeResource{Owner: -k.rule, Name: name})
	})
	if err != nil {
		return nil, err
	}
	// During startup the live readings are cleared before the first probe
	// round. Keep the last known alias across an explicit service restart,
	// never across an edit or reconnect. It is only an ownership reservation.
	var aliases []routeAlias
	err = scanRouteRows(ctx, q, `WITH readings AS (
   SELECT m.id AS monitor_id,m.id AS target_id,m.version,m.host,b.probe_id,b.run_id,s.resolved_ip FROM v2_dispatch_monitor m
   JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id
   LEFT JOIN v2_dispatch_monitor_state s ON s.monitor_id=m.id AND s.probe_id=b.probe_id AND s.version=m.version
   WHERE m.enabled AND NOT m.deleted
   UNION ALL SELECT m.id,p.id,m.version,m.host,b.probe_id,b.run_id,s.resolved_ip FROM v2_dispatch_monitor m
   JOIN v2_dispatch_monitor_probe b ON b.monitor_id=m.id
   JOIN v2_dispatch_monitor_port p ON p.monitor_id=m.id
   LEFT JOIN v2_dispatch_monitor_port_state s ON s.target_id=p.id AND s.probe_id=b.probe_id AND s.version=m.version
   WHERE m.enabled AND NOT m.deleted
  ) SELECT DISTINCT s.host,COALESCE(NULLIF(s.resolved_ip,''),(
    SELECT h.payload->>'resolved_ip' FROM v2_dispatch_history h
     WHERE h.source='entry' AND h.target_id=s.target_id AND h.probe_id=s.probe_id AND h.kind='sample'
       AND h.version=s.version AND h.created_at BETWEEN $1 AND $2
       AND (h.run_id=s.run_id OR EXISTS(SELECT FROM v2_dispatch_monitor_restart r
         WHERE r.monitor_id=s.monitor_id AND r.probe_id=s.probe_id AND r.version=s.version
           AND r.from_run=h.run_id AND r.to_run=s.run_id))
       AND h.success AND h.payload->>'resolved_ip'<>''
     ORDER BY h.created_at DESC,h.id DESC LIMIT 1),'')
  FROM readings s WHERE s.host !~ '^[0-9.]+$' AND position(':' in s.host)=0`, func(row *sql.Rows) error {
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
	if err != nil {
		return nil, err
	}
	refs.reserveAliases(aliases)
	// Delivery receipts remain evidence for their original assignment. Neither
	// a late receipt nor an old (possibly aliased) timer leases a standby IP.
	err = scanRouteRows(ctx, q, `SELECT DISTINCT host FROM v2_dispatch_check_target WHERE kind='pool'`, func(row *sql.Rows) error {
		var host string
		if err := row.Scan(&host); err != nil {
			return err
		}
		key := routeHealthHost(host)
		if owners := refs[key]; len(owners) > 0 {
			kept := slices.DeleteFunc(owners, func(owner routeResource) bool { return owner.Cooling })
			if len(kept) == 0 {
				delete(refs, key)
			} else {
				refs[key] = kept
			}
		}
		return nil
	})
	return refs, err
}
