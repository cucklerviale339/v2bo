package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	u "forest/go-api/internal/user"
)

type routeSourceKey struct {
	host, source         string
	group, address, rule int64
}
type routeCount struct {
	configured       bool
	people, received map[int64]bool
	nodes            map[string]bool
	ports            map[int64]bool
}
type routeActual struct {
	source                  routeSourceKey
	user, count, port, last int64
	node                    string
}

func receiptWindow(ctx context.Context, tx *sql.Tx, st RouteState, hours int) (int64, bool, error) {
	wanted := st.At - int64(hours)*3600
	var last int64
	err := tx.QueryRowContext(ctx, `SELECT failure_at FROM v2_entry_receipt_issue WHERE id=1`).Scan(&last)
	return max(st.Switched, wanted), last < wanted && st.Switched <= wanted, err
}

// The board needs the set of users and the set of endpoints separately,
// never their Cartesian product. Roster pages need counts per user and
// source. Only the individual drawer needs per-node details.
func routeReceipts(ctx context.Context, tx *sql.Tx, p *routeSnapshot, since, userID int64, board bool, fn func(routeActual)) error {
	const facts = `WITH facts AS (
 SELECT host,CASE WHEN precise THEN source ELSE 'unknown' END AS src,
 CASE WHEN precise THEN group_id ELSE 0 END AS grp,CASE WHEN precise THEN address_id ELSE 0 END AS scope,
 CASE WHEN precise THEN rule_id ELSE 0 END AS rule,user_id,node,port,delivered_at
 FROM v2_entry_receipt r WHERE delivered_at BETWEEN $1 AND $2 AND epoch=$3
 AND NOT EXISTS(SELECT FROM v2_entry_retired_account d WHERE d.user_id=r.user_id AND d.last_receipt>=r.id)`
	args := []any{since, p.state.At, p.state.Epoch}
	var query string
	switch {
	case userID > 0:
		args = append(args, userID)
		query = facts + ` AND user_id=$4)
 SELECT host,src,grp,scope,rule,user_id,node,port,count(*),max(delivered_at) FROM facts
 GROUP BY host,src,grp,scope,rule,user_id,node,port`
	case board:
		query = facts + `)
 SELECT host,src,grp,scope,rule,COALESCE(user_id,0),COALESCE(node,''),COALESCE(port,0),0,0 FROM facts
 GROUP BY host,src,grp,scope,rule,GROUPING SETS ((user_id),(node,port))`
	default:
		query = facts + `)
 SELECT host,src,grp,scope,rule,user_id,'',0,count(*),max(delivered_at) FROM facts
 GROUP BY host,src,grp,scope,rule,user_id`
	}
	return scanRouteRows(ctx, tx, query, func(rows *sql.Rows) error {
		var r routeActual
		if e := rows.Scan(&r.source.host, &r.source.source, &r.source.group, &r.source.address, &r.source.rule, &r.user, &r.node, &r.port, &r.count, &r.last); e != nil {
			return e
		}
		r.source.host = u.NormalizeDispatchHost(r.source.host)
		fn(r)
		return nil
	}, args...)
}

func (s *DBService) readRouteBoard(ctx context.Context, tx *sql.Tx, p *routeSnapshot, q RouteQuery) (RouteBoard, error) {
	b := RouteBoard{RouteState: p.state, Feedback: []*RouteGroup{}, Address: q.Address, Scopes: []*RouteScope{}, Groups: []*RouteGroup{}, Nodes: []*RouteNode{}, References: []*RouteRef{}, Changes: []RouteChange{}, Events: []RouteChange{}, Insiders: []RouteRuleCount{}, Issues: []string{}}
	var err error
	b.Since, b.Complete, err = receiptWindow(ctx, tx, p.state, q.Hours)
	if err != nil {
		return b, err
	}
	if !b.Complete {
		b.Issues = append(b.Issues, "响应记录尚未覆盖整个时间窗，人数只计算可核实的记录")
	}
	records, err := carrierRecords(ctx, tx)
	if err != nil {
		return b, err
	}
	b.Carriers = []RouteCarrier{}
	for _, v := range records {
		b.Carriers = append(b.Carriers, RouteCarrier{v.ID, v.Name, v.Carrier})
	}
	for _, id := range sortedRouteKeys(p.scopes) {
		if b.Address == 0 {
			b.Address = id
		}
		b.Scopes = append(b.Scopes, p.scopes[id])
	}
	for _, key := range sortedRouteKeys(p.nodes) {
		b.Nodes = append(b.Nodes, p.nodes[key])
	}
	for k, a := range p.links {
		if a.group == 0 {
			continue
		}
		g := p.groups[a.group]
		outcome, _ := p.memberOutcome(k.scope, k.user)
		switch routeStatusBucket(outcome) {
		case "expected":
			g.Expected++
			if k.scope > 0 {
				p.scopes[k.scope].Expected++
			}
		case "inactive":
			g.Inactive++
		case "covered":
			g.Covered++
			if outcome == "feedback" {
				g.FeedbackCovered++
			}
		case "default":
			g.Defaults++
			if k.scope > 0 {
				p.scopes[k.scope].Defaults++
			}
		case "unknown":
			g.Unknown++
		default:
			g.Hidden++
		}
	}
	// Include unassigned, replaced and currently invisible accounts. Their
	// presence cannot be inferred by summing per-group membership counts.
	if b.Address > 0 {
		for uid, a := range p.users {
			if !a.valid {
				continue
			}
			b.Breakdown.Valid++
			outcome, _ := p.memberOutcome(b.Address, uid)
			switch routeStatusBucket(outcome) {
			case "expected":
				b.Breakdown.Expected++
			case "covered":
				b.Breakdown.Covered++
				if outcome == "feedback" {
					b.Breakdown.FeedbackCovered++
				}
			case "default":
				b.Breakdown.Defaults++
			case "unknown":
				b.Breakdown.Unknown++
			default:
				b.Breakdown.Hidden++
			}
		}
	}
	// The old roster is evidence only. Include the roots of current memberships
	// even after a move, plus the historical numbers of migrated groups.
	err = scanRouteRows(ctx, tx, `SELECT DISTINCT coalesce(a.group_id,m.group_id),m.original_root FROM v2_entry_origin_map m
 LEFT JOIN v2_entry_assignment a ON a.address_id=m.address_id AND a.user_id=m.user_id
 WHERE m.original_root>0 AND m.address_id=$1 AND NOT EXISTS(SELECT FROM v2_entry_retired_account d WHERE d.user_id=m.user_id AND d.epoch=$2)
 ORDER BY 1,2`, func(rows *sql.Rows) error {
		var id, root int64
		if e := rows.Scan(&id, &root); e != nil {
			return e
		}
		if g := p.groups[id]; g != nil {
			g.Origins = append(g.Origins, root)
		}
		return nil
	}, b.Address, p.state.Epoch)
	if err != nil {
		return b, err
	}
	refs := map[routeSourceKey]*routeCount{}
	add := func(k routeSourceKey) *routeCount {
		if refs[k] == nil {
			refs[k] = &routeCount{people: map[int64]bool{}, received: map[int64]bool{}, nodes: map[string]bool{}, ports: map[int64]bool{}}
		}
		return refs[k]
	}
	for _, g := range p.groups {
		if !g.Active {
			continue
		}
		for _, host := range []string{g.NormalHost, g.TemporaryHost} {
			if host == "" {
				continue
			}
			source := "group"
			if g.Role == "feedback" {
				source = "feedback"
			}
			src := add(routeSourceKey{u.NormalizeDispatchHost(host), source, g.ID, g.Address, 0})
			src.configured = true
			for _, port := range p.ports(g.Address) {
				src.ports[port] = true
			}
		}
	}
	for _, n := range p.nodes {
		address := n.Address
		if n.Independent || p.scopes[address] == nil {
			address = 0
		}
		for _, branch := range strings.Split(n.Host, ",") {
			host, _, _ := strings.Cut(branch, "(")
			host = u.NormalizeDispatchHost(host)
			if host == "" {
				continue
			}
			src := add(routeSourceKey{host, "default", 0, address, 0})
			src.configured = true
			for _, port := range routeServingPorts(n.Port) {
				src.ports[port] = true
			}
		}
	}
	if err = collectGlobalReferences(ctx, tx, add); err != nil {
		return b, err
	}
	insiders := map[int64]map[int64]bool{}
	// The request-scoped board index shares identical projections. Compute
	// each projection's endpoint sets once, then count distinct accounts.
	type summary struct {
		refs            map[*routeCount]bool
		rules, defaults map[int64]bool
	}
	views := map[*u.RouteDecision]summary{}
	for uid, lines := range p.results {
		if len(lines) == 0 {
			continue
		}
		d, known := views[&lines[0]]
		if !known {
			d = summary{map[*routeCount]bool{}, map[int64]bool{}, map[int64]bool{}}
			for _, line := range lines {
				if line.Unknown || line.Host == "" {
					continue
				}
				if line.Source == "default" && line.Address > 0 {
					d.defaults[line.Address] = true
				}
				if line.Rule > 0 && (line.Source == "insider" || line.Source == "extra") {
					d.rules[line.Rule] = true
				}
				c := add(routeSourceKey{u.NormalizeDispatchHost(line.Host), line.Source, line.Group, line.Address, line.Rule})
				c.nodes[line.Node] = true
				c.ports[line.Port] = true
				d.refs[c] = true
			}
			if len(views) < 1024 {
				views[&lines[0]] = d
			}
		}
		for ref := range d.refs {
			ref.people[uid] = true
		}
		for rule := range d.rules {
			if insiders[rule] == nil {
				insiders[rule] = map[int64]bool{}
			}
			insiders[rule][uid] = true
		}
		for sid := range d.defaults {
			if sc := p.scopes[sid]; sc != nil && p.links[routeKey{sid, uid}].group == 0 {
				sc.Defaults++
			}
		}
	}
	actual := map[int64]map[int64]bool{}
	if err = routeReceipts(ctx, tx, p, b.Since, 0, true, func(r routeActual) {
		if r.user > 0 && r.source.group > 0 {
			if actual[r.source.group] == nil {
				actual[r.source.group] = map[int64]bool{}
			}
			actual[r.source.group][r.user] = true
		}
		c := add(r.source)
		if r.user > 0 {
			c.received[r.user] = true
		} else {
			if r.node != "" {
				c.nodes[r.node] = true
			}
			c.ports[r.port] = true
		}
	}); err != nil {
		return b, err
	}
	for _, id := range sortedRouteKeys(insiders) {
		b.Insiders = append(b.Insiders, RouteRuleCount{id, len(insiders[id])})
	}
	healthAt, err := s.routeHealthLookup(ctx, tx, p.state.At)
	if err != nil {
		return b, err
	}
	eligible := map[int64]bool{}
	if b.AutoEnabled && b.Snapshot == 0 {
		if err = scanRouteRows(ctx, tx, `SELECT g.id`+eligibleAutoGroups+`AND g.address_id=$1`, func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			eligible[id] = true
			return nil
		}, b.Address); err != nil {
			return b, err
		}
	}
	for _, id := range sortedRouteKeys(p.groups) {
		g := p.groups[id]
		if g.Role == "feedback" {
			g.Actual = len(actual[id])
			g.AutoStatus = "手动反馈，仅人工管理"
			g.Health = healthAt(g.Host, p.ports(0))
			b.Feedback = append(b.Feedback, g)
			continue
		}
		if g.Address != b.Address || !g.Active && !q.History {
			continue
		}
		g.Actual = len(actual[id])
		scope := p.scopes[g.Address]
		switch {
		case !g.Active:
			g.AutoStatus = "已归档"
		case b.Snapshot > 0:
			g.AutoStatus = "自动处理已暂停"
		case !b.AutoEnabled:
			g.AutoStatus = "全站已暂停"
		case scope == nil || !scope.Enabled:
			g.AutoStatus = "本范围已暂停"
		case g.ReviewAt > 0 || g.TemporaryHost != "":
			g.AutoStatus = "维护中，等待人工复核"
		case g.Kind == "confirmed" || g.Policy == "fixed" || g.ManualOnly:
			g.AutoStatus = "固定分组，人工处理"
		case scope.Nodes == 0 || len(p.ports(g.Address)) == 0:
			g.AutoStatus = "没有可用的绑定节点"
		case !eligible[id]:
			g.AutoStatus = "人工管控或故障事件待复核"
		case g.Policy == "failover":
			g.AutoStatus = "仅评估整组保通"
		default:
			g.AutoStatus = "按证据评估"
		}
		g.Health = healthAt(g.Host, p.ports(g.Address))
		g.PromotionReason = routePromotionReason(p, g)
		b.Groups = append(b.Groups, g)
	}
	query := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(q.Search)), ".")
	// A global target with real per-scope recipients should not also
	// appear as a second, empty unbound entry.
	for k, c := range refs {
		if (k.source != "insider" && k.source != "feedback") || k.address == 0 || len(c.people) == 0 {
			continue
		}
		reserved := k
		reserved.address = 0
		if v := refs[reserved]; v != nil && len(v.people)+len(v.received) == 0 {
			delete(refs, reserved)
		}
	}
	for k, c := range refs {
		if query != "" && !strings.Contains(k.host, query) {
			continue
		}
		health := healthAt(k.host, sortedRouteKeys(c.ports))
		b.References = append(b.References, &RouteRef{Configured: c.configured || len(c.people) > 0, Host: k.host, Source: k.source, Group: k.group, Address: k.address, Rule: k.rule, Users: len(c.people), Nodes: len(c.nodes), Actual: len(c.received), Health: health})
	}
	sort.Slice(b.References, func(i, j int) bool {
		a, z := b.References[i], b.References[j]
		if a.Users != z.Users {
			return a.Users > z.Users
		}
		if a.Host != z.Host {
			return a.Host < z.Host
		}
		if a.Source != z.Source {
			return a.Source < z.Source
		}
		if a.Address != z.Address {
			return a.Address < z.Address
		}
		if a.Group != z.Group {
			return a.Group < z.Group
		}
		return a.Rule < z.Rule
	})
	err = scanRouteRows(ctx, tx, `WITH scoped AS (
  SELECT id,summary,marked_at,closed_at,command FROM v2_entry_change WHERE routing_epoch=$1 AND (address_id=0 OR address_id=$2 OR $2=0)
 ), selected AS (SELECT id FROM scoped ORDER BY id DESC LIMIT 200)
 SELECT id,summary,marked_at,closed_at FROM scoped WHERE id IN (SELECT id FROM selected)
 OR (closed_at=0 AND (command IN ('split','temporary') OR marked_at>0)) ORDER BY id DESC`, func(rows *sql.Rows) error {
		var c RouteChange
		var raw []byte
		var id, marked, closed int64
		if e := rows.Scan(&id, &raw, &marked, &closed); e != nil {
			return e
		}
		if e := json.Unmarshal(raw, &c); e != nil {
			return e
		}
		c.ID = id
		c.Marked = marked
		c.Closed = closed
		if c.Closed != 0 {
			c.Recoverable = false
		}
		b.Changes = append(b.Changes, c)
		if c.Recoverable || c.Marked > 0 || c.Action == "split" || c.Action == "temporary" {
			b.Events = append(b.Events, c)
		}
		return nil
	}, p.state.Epoch, b.Address)
	return b, err
}

func matchesRouteSource(q RouteQuery, k routeSourceKey) bool {
	return (!q.Unbound || k.address == 0) && (q.Address == 0 || k.address == q.Address) && (q.Group == 0 || k.group == q.Group) && (q.Rule == 0 || k.rule == q.Rule) && (q.Host == "" || k.host == q.Host) && (q.Source == "" || q.Source == k.source)
}
func readRouteMembers(ctx context.Context, tx *sql.Tx, p *routeSnapshot, q RouteQuery) (RouteMembers, error) {
	out := RouteMembers{At: p.state.At, Items: []RouteMember{}, IDs: []int64{}}
	q.Host = u.NormalizeDispatchHost(q.Host)
	var err error
	out.Since, out.Complete, err = receiptWindow(ctx, tx, p.state, q.Hours)
	if err != nil {
		return out, err
	}
	actual := map[int64]int{}
	var receipts []RouteReceipt
	if !q.All || q.Filter == "actual" {
		if err = routeReceipts(ctx, tx, p, out.Since, q.User, false, func(r routeActual) {
			if matchesRouteSource(q, r.source) {
				actual[r.user] += int(r.count)
				if q.User > 0 && r.user == q.User {
					receipts = append(receipts, RouteReceipt{Host: r.source.host, Node: r.node, Source: r.source.source, Rule: r.source.rule, Address: r.source.address, Group: r.source.group, Port: r.port, Count: r.count, LastAt: r.last})
				}
			}
		}); err != nil {
			return out, err
		}
	}
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Size <= 0 || q.Size > 500 {
		q.Size = 50
	}
	start := (q.Page - 1) * q.Size
	for _, id := range p.memberIDs(q) {
		acc := p.users[id]
		if q.Valid && !acc.valid || q.User > 0 && id != q.User {
			continue
		}
		a := p.links[routeKey{q.Address, id}]
		rosterScope := q.Address
		if q.Group > 0 && q.Source == "feedback" {
			a = p.links[routeKey{0, id}]
			rosterScope = 0
		}
		if q.Filter == "actual" {
			if actual[id] == 0 {
				continue
			}
		} else if q.Group > 0 && a.group != q.Group {
			continue
		}
		outcome, reason := p.memberOutcome(rosterScope, id)
		status := routeStatusBucket(outcome)
		if q.Filter != "" && q.Filter != "actual" && status != q.Filter && outcome != q.Filter {
			continue
		}
		if q.Filter != "actual" && (q.Unbound || q.Host != "" || q.Source != "" || q.Rule > 0) {
			match := false
			for _, r := range p.results[id] {
				if !r.Unknown && matchesRouteSource(q, routeSourceKey{u.NormalizeDispatchHost(r.Host), r.Source, r.Group, r.Address, r.Rule}) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		out.Total++
		if q.All {
			out.IDs = append(out.IDs, id)
			continue
		}
		if out.Total <= start || len(out.Items) >= q.Size {
			continue
		}
		m := RouteMember{Conditional: a.defaults != "", ID: id, FeedbackGroup: p.links[routeKey{0, id}].group, Email: acc.email, Group: a.group, Status: status, Valid: acc.valid, Reason: reason, Actual: actual[id], Routes: []RouteLine{}}
		for _, r := range p.results[id] {
			if q.Address == 0 || q.Address == r.Address || r.Source == "extra" {
				m.Routes = append(m.Routes, routeAsLine(r))
			}
		}
		out.Items = append(out.Items, m)
	}
	if q.User > 0 && len(out.Items) == 1 {
		account := p.users[q.User]
		out.Items[0].Downloadable = account.downloadable
		if account.downloadable && !account.valid {
			current, err := u.RequestRouteDecisions(ctx, tx, p.state.At, []int64{q.User}, q.UA)
			if err != nil {
				return out, err
			}
			for _, d := range current {
				if q.Address == 0 || q.Address == d.Address || d.Source == "extra" {
					out.Items[0].Routes = append(out.Items[0].Routes, routeAsLine(d))
				}
			}
		}
		if err := scanRouteRows(ctx, tx, `SELECT source_group FROM v2_entry_restriction WHERE user_id=$1 AND released_at=0 ORDER BY source_group`, func(row *sql.Rows) error {
			var group int64
			if err := row.Scan(&group); err != nil {
				return err
			}
			out.Items[0].Restrictions = append(out.Items[0].Restrictions, group)
			return nil
		}, q.User); err != nil {
			return out, err
		}
		sort.Slice(receipts, func(i, j int) bool {
			a, b := receipts[i], receipts[j]
			if a.LastAt != b.LastAt {
				return a.LastAt > b.LastAt
			}
			if a.Host != b.Host {
				return a.Host < b.Host
			}
			return a.Node < b.Node
		})
		out.Items[0].Receipts = receipts
		lines, e := u.RequestRouteDecisionsWithoutInsider(ctx, tx, p.state.At, []int64{q.User}, q.UA)
		if e != nil {
			return out, e
		}
		for _, d := range lines {
			out.Items[0].Under = append(out.Items[0].Under, routeAsLine(d))
		}
		if out.Items[0].FeedbackGroup > 0 {
			base, err := u.RequestRouteDecisionsWithoutOverrides(ctx, tx, p.state.At, []int64{q.User}, q.UA)
			if err != nil {
				return out, err
			}
			for _, d := range base {
				out.Items[0].Base = append(out.Items[0].Base, routeAsLine(d))
			}
		}
	}
	return out, nil
}

type routeDetail struct {
	Change        RouteChange         `json:"change"`
	Items         []RouteImpact       `json:"items"`
	NodeSets      [][]string          `json:"node_sets,omitempty"`
	DeletedGroups []RouteDeletedGroup `json:"deleted_groups,omitempty"`
}

func readRouteChange(ctx context.Context, tx *sql.Tx, st RouteState, id int64) (routeDetail, error) {
	var detail routeDetail
	var summary, body []byte
	var marked, closed int64
	err := tx.QueryRowContext(ctx, `SELECT summary,detail,marked_at,closed_at FROM v2_entry_change WHERE id=$1 AND routing_epoch=$2`, id, st.Epoch).Scan(&summary, &body, &marked, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return detail, errors.New("找不到变更记录")
	}
	if err != nil {
		return detail, err
	}
	var result RouteResult
	if err = json.Unmarshal(summary, &detail.Change); err != nil {
		return detail, err
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return detail, err
	}
	detail.Change.ID = id
	detail.Change.Marked = marked
	detail.Change.Closed = closed
	if closed != 0 {
		detail.Change.Recoverable = false
	}
	detail.Items = result.Items
	detail.NodeSets = result.NodeSets
	detail.DeletedGroups = result.DeletedGroups
	return detail, nil
}
